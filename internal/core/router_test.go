// SPDX-License-Identifier: MIT

package core

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"testing/fstest"
	"time"
)

type routerFixture struct {
	t      *testing.T
	clock  *testClock
	pm     *PasswordManager
	router *Router
}

func newRouterFixture(t *testing.T) *routerFixture {
	// A real directory with a file outside it, to check traversal.
	base := t.TempDir()
	dir := filepath.Join(base, "web")
	for name, content := range map[string]string{
		"web/index.html": "<!doctype html><title>x</title>", "web/app.js": "export const a = 1;",
		"web/lib.js": "export const b = 2;", "web/style.css": "body{}", "web/.hidden": "secret",
		"web/sub/file.txt": "nested", "outside.txt": "outside",
	} {
		p := filepath.Join(base, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	clock := newClock()
	pm := NewPasswordManager(clock.Now, fixed("maple-river-42"))
	return &routerFixture{t, clock, pm, NewRouter(pm, NewSessionStore(), NewRateLimiter(clock.Now), os.DirFS(dir))}
}

func (f *routerFixture) route(req Request) Response {
	return f.router.Route(req, "1.1.1.1").HTTPResponse()
}

func (f *routerFixture) login(password string) Response {
	return f.route(request("POST", "/api/login", `{"password":"`+password+`"}`,
		[2]string{"Host", "192.168.1.10:8080"}, [2]string{"Content-Type", "application/json"}))
}

func tokenOf(r Response) string {
	cookie, _ := r.Header("Set-Cookie")
	return ParseCookies(cookie)[CookieName]
}

func (f *routerFixture) token() string {
	token := tokenOf(f.login("maple-river-42"))
	if token == "" {
		f.t.Fatal("no token")
	}
	return token
}

func wsRequest(cookie, origin string) Request {
	headers := [][2]string{
		{"Host", "192.168.1.10:8080"}, {"Upgrade", "websocket"}, {"Connection", "keep-alive, Upgrade"},
		{"Sec-WebSocket-Key", "dGhlIHNhbXBsZSBub25jZQ=="}, {"Sec-WebSocket-Version", "13"},
	}
	if origin != "" {
		headers = append(headers, [2]string{"Origin", origin})
	}
	if cookie != "" {
		headers = append(headers, [2]string{"Cookie", cookie})
	}
	return request("GET", "/ws", "", headers...)
}

const goodOrigin = "http://192.168.1.10:8080"

func TestCorrectPasswordReturns204AndSessionCookie(t *testing.T) {
	f := newRouterFixture(t)
	r := f.login("maple-river-42")
	equal(t, r.Status, 204)
	equal(t, len(r.Body), 0)
	cookie, _ := r.Header("Set-Cookie")
	if !regexp.MustCompile(`^lanshare_session=[0-9a-f]{64}; HttpOnly; SameSite=Strict; Path=/$`).MatchString(cookie) {
		t.Errorf("cookie %q", cookie)
	}
	equal(t, tokenOf(r) == tokenOf(f.login("maple-river-42")), false, "every login gets a new token")
}

func TestPasswordIsCaseAndDashInsensitive(t *testing.T) {
	equal(t, newRouterFixture(t).login("Maple River 42").Status, 204)
}

func TestWrongPasswordReturns401WithoutCookie(t *testing.T) {
	r := newRouterFixture(t).login("maple-river-43")
	equal(t, r.Status, 401)
	_, cookie := r.Header("Set-Cookie")
	equal(t, cookie, false)
	equal(t, string(r.Body), `{"error":"wrong_password"}`)
}

func TestExpiredPasswordReturns401(t *testing.T) {
	clock := newClock()
	n := 0
	pm := NewPasswordManager(clock.Now, WithGenerator(func() string {
		n++
		if n == 1 {
			return "maple-river-42"
		}
		return "other-word-55"
	}))
	router := NewRouter(pm, NewSessionStore(), NewRateLimiter(clock.Now), nil)
	clock.advance(24 * time.Hour)
	login := func(p string) Response {
		return router.Route(request("POST", "/api/login", `{"password":"`+p+`"}`), "1.2.3.4").HTTPResponse()
	}
	r := login("maple-river-42")
	equal(t, r.Status, 401)
	_, cookie := r.Header("Set-Cookie")
	equal(t, cookie, false)
	equal(t, login("other-word-55").Status, 204)
}

func TestMalformedLoginBodyIs400(t *testing.T) {
	f := newRouterFixture(t)
	for _, body := range []string{"password=x", "null", "[1]", `{"password":5}`, ""} {
		r := f.route(request("POST", "/api/login", body))
		equal(t, r.Status, 400, body)
		equal(t, string(r.Body), `{"error":"bad_request"}`, body)
	}
	r := f.route(request("GET", "/api/login", ""))
	equal(t, r.Status, 405)
	allow, _ := r.Header("Allow")
	equal(t, allow, "POST")
}

func TestCrossOriginLoginIsRefused(t *testing.T) {
	r := newRouterFixture(t).route(request("POST", "/api/login", `{"password":"maple-river-42"}`,
		[2]string{"Host", "192.168.1.10:8080"}, [2]string{"Origin", "http://evil.example"}))
	equal(t, r.Status, 403)
	equal(t, string(r.Body), `{"error":"bad_origin"}`)
	_, cookie := r.Header("Set-Cookie")
	equal(t, cookie, false)
}

func TestLogoutClearsSession(t *testing.T) {
	f := newRouterFixture(t)
	token := f.token()
	r := f.route(request("POST", "/api/logout", "", [2]string{"Cookie", "lanshare_session=" + token}))
	equal(t, r.Status, 204)
	cookie, _ := r.Header("Set-Cookie")
	equal(t, cookie, "lanshare_session=; HttpOnly; SameSite=Strict; Path=/; Max-Age=0")
	equal(t, f.router.IsSessionValid(token), false)
}

func TestStatusWithoutOrWithBadCookie(t *testing.T) {
	f := newRouterFixture(t)
	for _, cookie := range []string{"", "lanshare_session=" + strings.Repeat("a", 64)} {
		r := f.route(request("GET", "/api/status", "", [2]string{"Cookie", cookie}))
		equal(t, r.Status, 200)
		ct, _ := r.Header("Content-Type")
		equal(t, ct, "application/json; charset=utf-8")
		equal(t, string(r.Body), `{"authenticated":false,"expiresAt":null}`)
	}
}

func TestStatusWithValidCookie(t *testing.T) {
	f := newRouterFixture(t)
	r := f.route(request("GET", "/api/status", "", [2]string{"Cookie", "theme=dark; lanshare_session=" + f.token()}))
	body := decodeJSON(t, r.Body)
	equal(t, body["authenticated"], any(true))
	equal(t, body["expiresAt"], any(float64(f.pm.Current().ExpiresAt.Unix())))
}

func TestWebSocketWithoutCookieIs401(t *testing.T) {
	f := newRouterFixture(t)
	for _, cookie := range []string{"", "lanshare_session=nope"} {
		result := f.router.Route(wsRequest(cookie, goodOrigin), "1.1.1.1")
		_, upgraded := result.(Upgrade)
		equal(t, upgraded, false)
		equal(t, result.HTTPResponse().Status, 401)
		equal(t, string(result.HTTPResponse().Body), `{"error":"unauthorized"}`)
	}
}

func TestWebSocketWithValidCookieUpgrades(t *testing.T) {
	f := newRouterFixture(t)
	token := f.token()
	u, ok := f.router.Route(wsRequest("lanshare_session="+token, goodOrigin), "1.1.1.1").(Upgrade)
	if !ok {
		t.Fatal("expected upgrade")
	}
	equal(t, u.Token, token)
	// Example from RFC 6455 section 1.3.
	equal(t, string(u.Response.Serialize(true)), "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: s3pPLMBiTxaQ9kYGzzhZRbK+xOo=\r\n\r\n")
}

func TestWebSocketAfterRenewIs401(t *testing.T) {
	f := newRouterFixture(t)
	token := f.token()
	f.pm.Renew()
	equal(t, f.route(wsRequest("lanshare_session="+token, goodOrigin)).Status, 401)
}

func TestWebSocketFromOtherOriginIsRefused(t *testing.T) {
	f := newRouterFixture(t)
	r := f.route(wsRequest("lanshare_session="+f.token(), "http://192.168.1.99:3000"))
	equal(t, r.Status, 403)
}

func TestPlainGetOnWsWithCookieNeedsUpgrade(t *testing.T) {
	f := newRouterFixture(t)
	r := f.route(request("GET", "/ws", "", [2]string{"Cookie", "lanshare_session=" + f.token()}))
	equal(t, r.Status, 426)
	equal(t, string(r.Serialize(true)), "HTTP/1.1 426 Upgrade Required\r\nUpgrade: websocket\r\nSec-WebSocket-Version: 13\r\nContent-Length: 0\r\nConnection: close\r\n\r\n")
}

func TestServesIndexAndAssetsWithContentTypes(t *testing.T) {
	f := newRouterFixture(t)
	index := f.route(request("GET", "/", ""))
	equal(t, index.Status, 200)
	ct, _ := index.Header("Content-Type")
	equal(t, ct, "text/html; charset=utf-8")
	equal(t, string(index.Body), "<!doctype html><title>x</title>")
	_, csp := index.Header("Content-Security-Policy")
	equal(t, csp, true)
	for path, want := range map[string]string{
		"/app.js": "text/javascript; charset=utf-8", "/lib.js": "text/javascript; charset=utf-8",
		"/style.css": "text/css; charset=utf-8", "/sub/file.txt": "text/plain; charset=utf-8",
	} {
		r := f.route(request("GET", path, ""))
		equal(t, r.Status, 200, path)
		got, _ := r.Header("Content-Type")
		equal(t, got, want, path)
	}
	equal(t, f.route(request("GET", "/missing.js", "")).Status, 404)
	equal(t, f.route(request("POST", "/app.js", "")).Status, 405)
}

func TestNoPathTraversal(t *testing.T) {
	f := newRouterFixture(t)
	for _, path := range []string{"/../outside.txt", "/%2e%2e/outside.txt", "/sub/../../outside.txt", "/..%2foutside.txt",
		"/.hidden", "/sub/..%5c..%5coutside.txt", "/%00", "/sub", "/./index.html", "//", "/%zz", "/%ff"} {
		equal(t, f.route(request("GET", path, "")).Status, 404, path)
	}
}

func TestNoWebRootGives404(t *testing.T) {
	f := newRouterFixture(t)
	r := NewRouter(f.pm, NewSessionStore(), NewRateLimiter(nil), nil)
	equal(t, r.Route(request("GET", "/", ""), "1").HTTPResponse().Status, 404)
	empty := NewRouter(f.pm, NewSessionStore(), NewRateLimiter(nil), fstest.MapFS{})
	equal(t, empty.Route(request("GET", "/", ""), "1").HTTPResponse().Status, 404)
}
