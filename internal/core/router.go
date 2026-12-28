// SPDX-License-Identifier: MIT

package core

import (
	"encoding/json"
	"io/fs"
	"net/url"
	"path"
	"strconv"
	"strings"
	"unicode/utf8"
)

// CookieName is the session cookie.
const CookieName = "lanshare_session"

// RouteResult is a Respond or an Upgrade.
type RouteResult interface {
	// HTTPResponse is what to send first.
	HTTPResponse() Response
}

// Respond answers and closes.
type Respond struct{ Response Response }

// Upgrade is a valid WebSocket upgrade from a logged-in browser: send Response
// (101) and then speak WebSocket on the connection.
type Upgrade struct {
	Token    string
	Response Response
}

// HTTPResponse implements RouteResult.
func (r Respond) HTTPResponse() Response { return r.Response }

// HTTPResponse implements RouteResult.
func (u Upgrade) HTTPResponse() Response { return u.Response }

// Router maps requests to responses: the JSON API, the WebSocket upgrade and
// the static page. It holds no sockets.
type Router struct {
	Passwords *PasswordManager
	Sessions  *SessionStore
	Limiter   *RateLimiter
	web       fs.FS
}

// NewRouter serves the page from web (nil: every file is 404).
func NewRouter(passwords *PasswordManager, sessions *SessionStore, limiter *RateLimiter, web fs.FS) *Router {
	passwords.AddObserver(func(Current) { sessions.RemoveAll() })
	return &Router{Passwords: passwords, Sessions: sessions, Limiter: limiter, web: web}
}

// IsSessionValid reports whether token is a session of the current password.
func (r *Router) IsSessionValid(token string) bool {
	return r.Sessions.IsValid(token, r.Passwords.Current().Generation)
}

// Route handles one request. remoteAddr is the client's IP, without a port.
func (r *Router) Route(req Request, remoteAddr string) RouteResult {
	switch req.Path {
	case "/api/status":
		if req.Method != "GET" && req.Method != "HEAD" {
			return Respond{methodNotAllowed("GET")}
		}
		return Respond{r.status(req)}
	case "/api/login":
		if req.Method != "POST" {
			return Respond{methodNotAllowed("POST")}
		}
		return Respond{r.login(req, remoteAddr)}
	case "/api/logout":
		if req.Method != "POST" {
			return Respond{methodNotAllowed("POST")}
		}
		return Respond{r.logout(req)}
	case "/ws":
		return r.upgrade(req)
	}
	if req.Method != "GET" && req.Method != "HEAD" {
		return Respond{methodNotAllowed("GET, HEAD")}
	}
	return Respond{r.staticFile(req.Path)}
}

func (r *Router) status(req Request) Response {
	token := req.Cookies()[CookieName]
	current := r.Passwords.Current()
	authenticated := r.Sessions.IsValid(token, current.Generation)
	var expires any
	if authenticated {
		expires = current.ExpiresAt.Unix()
	}
	return JSON(200, map[string]any{"authenticated": authenticated, "expiresAt": expires})
}

func (r *Router) login(req Request, remoteAddr string) Response {
	if wait, limited := r.Limiter.RetryAfter(remoteAddr); limited {
		return JSON(429, map[string]any{"error": "rate_limited", "retryAfter": wait}, [2]string{"Retry-After", strconv.Itoa(wait)})
	}
	if origin, ok := req.Header("Origin"); ok && !sameOrigin(origin, req) {
		return JSON(403, map[string]any{"error": "bad_origin"})
	}
	var object map[string]any
	err := json.Unmarshal(req.Body, &object)
	password, ok := object["password"].(string)
	if err != nil || !ok {
		return JSON(400, map[string]any{"error": "bad_request"})
	}
	if !r.Passwords.Verify(password) {
		r.Limiter.RecordFailure(remoteAddr)
		return JSON(401, map[string]any{"error": "wrong_password"})
	}
	r.Limiter.RecordSuccess(remoteAddr)
	token := r.Sessions.Create(r.Passwords.Current().Generation)
	return Response{Status: 204, Headers: [][2]string{
		{"Set-Cookie", CookieName + "=" + token + "; HttpOnly; SameSite=Strict; Path=/"},
		{"Cache-Control", "no-store"},
	}}
}

func (r *Router) logout(req Request) Response {
	if token, ok := req.Cookies()[CookieName]; ok {
		r.Sessions.Remove(token)
	}
	return Response{Status: 204, Headers: [][2]string{
		{"Set-Cookie", CookieName + "=; HttpOnly; SameSite=Strict; Path=/; Max-Age=0"},
		{"Cache-Control", "no-store"},
	}}
}

func (r *Router) upgrade(req Request) RouteResult {
	if req.Method != "GET" {
		return Respond{methodNotAllowed("GET")}
	}
	token := req.Cookies()[CookieName]
	if token == "" || !r.IsSessionValid(token) {
		return Respond{JSON(401, map[string]any{"error": "unauthorized"})}
	}
	// Stop other web pages on the network from opening the stream in the user's browser.
	if origin, ok := req.Header("Origin"); ok && !sameOrigin(origin, req) {
		return Respond{JSON(403, map[string]any{"error": "bad_origin"})}
	}
	key, ok := HandshakeKey(req)
	if !ok {
		return Respond{Response{Status: 426, Headers: [][2]string{{"Upgrade", "websocket"}, {"Sec-WebSocket-Version", "13"}}}}
	}
	return Upgrade{Token: token, Response: HandshakeResponse(key)}
}

// sameOrigin: Origin "http://host:port" must name the host:port the request was sent to.
func sameOrigin(origin string, req Request) bool {
	host, ok := req.Header("Host")
	if !ok {
		return false
	}
	host, origin = strings.ToLower(host), strings.ToLower(origin)
	return origin == "http://"+host || origin == "https://"+host
}

func methodNotAllowed(allow string) Response {
	r := Text(405, "Method Not Allowed")
	r.Headers = append(r.Headers, [2]string{"Allow", allow})
	return r
}

var contentTypes = map[string]string{
	".html":        "text/html; charset=utf-8",
	".js":          "text/javascript; charset=utf-8",
	".mjs":         "text/javascript; charset=utf-8",
	".css":         "text/css; charset=utf-8",
	".json":        "application/json; charset=utf-8",
	".svg":         "image/svg+xml",
	".png":         "image/png",
	".ico":         "image/x-icon",
	".webmanifest": "application/manifest+json",
	".txt":         "text/plain; charset=utf-8",
}

var securityHeaders = [][2]string{
	{"X-Content-Type-Options", "nosniff"},
	{"Referrer-Policy", "no-referrer"},
	{"X-Frame-Options", "DENY"},
	{"Content-Security-Policy", "default-src 'self'; img-src 'self' blob: data:; media-src 'self' blob:; connect-src 'self' ws: wss:; style-src 'self' 'unsafe-inline'; script-src 'self'; object-src 'none'; base-uri 'none'; frame-ancestors 'none'"},
}

// resolveStaticPath maps a URL path to a file name in the web root, if allowed.
func resolveStaticPath(urlPath string) (string, bool) {
	decoded, err := url.PathUnescape(urlPath)
	if err != nil || !utf8.ValidString(decoded) {
		return "", false
	}
	if decoded == "/" || decoded == "" {
		decoded = "/index.html"
	}
	if !strings.HasPrefix(decoded, "/") || strings.ContainsAny(decoded, "\x00\\") {
		return "", false
	}
	var parts []string
	for _, part := range strings.Split(decoded, "/") {
		if part == "" {
			continue
		}
		// Rejects "..", "." and hidden files such as .DS_Store.
		if strings.HasPrefix(part, ".") {
			return "", false
		}
		parts = append(parts, part)
	}
	name := strings.Join(parts, "/")
	return name, fs.ValidPath(name) && name != ""
}

func (r *Router) staticFile(urlPath string) Response {
	if name, ok := resolveStaticPath(urlPath); ok && r.web != nil {
		// Reading a directory fails, so it is a 404 too.
		if data, err := fs.ReadFile(r.web, name); err == nil {
			contentType, known := contentTypes[strings.ToLower(path.Ext(name))]
			if !known {
				contentType = "application/octet-stream"
			}
			headers := [][2]string{{"Content-Type", contentType}, {"Cache-Control", "no-cache"}}
			return Response{Status: 200, Headers: append(headers, securityHeaders...), Body: data}
		}
	}
	response := Text(404, "Not Found")
	response.Headers = append(response.Headers, securityHeaders...)
	return response
}
