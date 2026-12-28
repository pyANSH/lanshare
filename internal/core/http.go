// SPDX-License-Identifier: MIT

package core

import (
	"bytes"
	"encoding/json"
	"strconv"
	"strings"
	"unicode"
)

// Request size limits.
const (
	MaxHeaderBytes = 16 * 1024
	MaxBodyBytes   = 4 * 1024
)

// Request is a parsed HTTP/1.x request.
type Request struct {
	Method string
	// Path is the target without the query string, still percent encoded.
	Path    string
	Query   string
	Version string
	// Headers are in arrival order with their original names.
	Headers [][2]string
	Body    []byte
}

// Header returns the first value of a header, matched case-insensitively.
func (r Request) Header(name string) (string, bool) { return header(r.Headers, name) }

func header(headers [][2]string, name string) (string, bool) {
	for _, h := range headers {
		if strings.EqualFold(h[0], name) {
			return h[1], true
		}
	}
	return "", false
}

// Cookies are all cookies from every Cookie header; the first of a name wins.
func (r Request) Cookies() map[string]string {
	result := map[string]string{}
	for _, field := range r.Headers {
		if !strings.EqualFold(field[0], "cookie") {
			continue
		}
		for k, v := range ParseCookies(field[1]) {
			if _, ok := result[k]; !ok {
				result[k] = v
			}
		}
	}
	return result
}

// ParseCookies parses a Cookie header value: "a=1; b=2". Quoted values are unquoted.
func ParseCookies(value string) map[string]string {
	trim := func(s string) string {
		return strings.TrimFunc(s, func(r rune) bool { return r == '\t' || unicode.Is(unicode.Zs, r) })
	}
	result := map[string]string{}
	for _, part := range strings.Split(value, ";") {
		name, v, ok := strings.Cut(trim(part), "=")
		if !ok {
			continue
		}
		name, v = trim(name), trim(v)
		if len(v) >= 2 && strings.HasPrefix(v, `"`) && strings.HasSuffix(v, `"`) {
			v = v[1 : len(v)-1]
		}
		if _, seen := result[name]; name == "" || seen {
			continue
		}
		result[name] = v
	}
	return result
}

// OutcomeKind says what ParseRequest found.
type OutcomeKind int

const (
	// Complete is a whole request.
	Complete OutcomeKind = iota
	// Incomplete needs more bytes.
	Incomplete
	// Invalid is malformed; answer with Status and close.
	Invalid
	// TooLarge is over a size limit; answer with Status (431 or 413) and close.
	TooLarge
)

// Outcome is the result of ParseRequest.
type Outcome struct {
	Kind    OutcomeKind
	Request Request
	// Consumed is how many input bytes belong to a Complete request.
	Consumed int
	// Status answers an Invalid or TooLarge request.
	Status int
}

func invalid(status int) Outcome  { return Outcome{Kind: Invalid, Status: status} }
func tooLarge(status int) Outcome { return Outcome{Kind: TooLarge, Status: status} }

// ParseRequest parses the request at the start of data.
func ParseRequest(data []byte) Outcome {
	headerEnd := bytes.Index(data, []byte("\r\n\r\n"))
	if headerEnd < 0 {
		if len(data) > MaxHeaderBytes {
			return tooLarge(431)
		}
		return Outcome{Kind: Incomplete}
	}
	if headerEnd > MaxHeaderBytes {
		return tooLarge(431)
	}
	lines := strings.Split(string(data[:headerEnd]), "\r\n")
	parts := strings.Split(lines[0], " ")
	if len(parts) != 3 {
		return invalid(400)
	}
	method, target, version := parts[0], parts[1], parts[2]
	if method == "" || strings.ContainsFunc(method, func(r rune) bool { return r < 'A' || r > 'Z' }) {
		return invalid(400)
	}
	if version != "HTTP/1.1" && version != "HTTP/1.0" {
		return invalid(505)
	}
	if !strings.HasPrefix(target, "/") {
		return invalid(400)
	}

	var headers [][2]string
	var lengths []string
	chunked := false
	for _, line := range lines[1:] {
		name, value, ok := strings.Cut(line, ":")
		if !ok || name == "" || strings.ContainsAny(name, " \t") {
			return invalid(400)
		}
		value = strings.Trim(value, " \t")
		headers = append(headers, [2]string{name, value})
		if strings.EqualFold(name, "transfer-encoding") {
			chunked = true
		}
		if strings.EqualFold(name, "content-length") {
			lengths = append(lengths, value)
		}
	}
	if chunked {
		return invalid(501)
	}
	length := 0
	if len(lengths) > 0 {
		first := lengths[0]
		for _, other := range lengths[1:] {
			if other != first {
				return invalid(400)
			}
		}
		if first == "" || len(first) > 10 || strings.ContainsFunc(first, func(r rune) bool { return r < '0' || r > '9' }) {
			return invalid(400)
		}
		n, err := strconv.ParseInt(first, 10, 64)
		if err != nil {
			return invalid(400)
		}
		if n > MaxBodyBytes {
			return tooLarge(413)
		}
		length = int(n)
	}
	bodyStart := headerEnd + 4
	if len(data) < bodyStart+length {
		return Outcome{Kind: Incomplete}
	}
	path, query, _ := strings.Cut(target, "?")
	path, _, _ = strings.Cut(path, "#")
	return Outcome{
		Kind: Complete,
		Request: Request{Method: method, Path: path, Query: query, Version: version, Headers: headers,
			Body: bytes.Clone(data[bodyStart : bodyStart+length])},
		Consumed: bodyStart + length,
	}
}

// Response is an HTTP response.
type Response struct {
	Status  int
	Headers [][2]string
	Body    []byte
}

// Header returns the first value of a header, matched case-insensitively.
func (r Response) Header(name string) (string, bool) { return header(r.Headers, name) }

// JSON is a JSON response with sorted keys.
func JSON(status int, object map[string]any, headers ...[2]string) Response {
	data, err := json.Marshal(object)
	if err != nil {
		data = []byte("{}")
	}
	return Response{
		Status:  status,
		Headers: append([][2]string{{"Content-Type", "application/json; charset=utf-8"}, {"Cache-Control", "no-store"}}, headers...),
		Body:    data,
	}
}

// Text is a plain text response.
func Text(status int, text string) Response {
	return Response{
		Status:  status,
		Headers: [][2]string{{"Content-Type", "text/plain; charset=utf-8"}, {"Cache-Control", "no-store"}},
		Body:    []byte(text),
	}
}

// Serialize returns the wire bytes. It adds Content-Length (except for
// 1xx/204/304) and Connection: close (except for 101) unless present.
// includeBody false is for HEAD.
func (r Response) Serialize(includeBody bool) []byte {
	fields := append([][2]string{}, r.Headers...)
	noBody := r.Status == 204 || r.Status == 304 || (r.Status >= 100 && r.Status < 200)
	if _, ok := r.Header("Content-Length"); !noBody && !ok {
		fields = append(fields, [2]string{"Content-Length", strconv.Itoa(len(r.Body))})
	}
	if _, ok := r.Header("Connection"); r.Status != 101 && !ok {
		fields = append(fields, [2]string{"Connection", "close"})
	}
	var out bytes.Buffer
	out.WriteString("HTTP/1.1 " + strconv.Itoa(r.Status) + " " + Reason(r.Status) + "\r\n")
	// Never let a value break the header block.
	clean := strings.NewReplacer("\r", "", "\n", "")
	for _, f := range fields {
		out.WriteString(f[0] + ": " + clean.Replace(f[1]) + "\r\n")
	}
	out.WriteString("\r\n")
	if includeBody && !noBody {
		out.Write(r.Body)
	}
	return out.Bytes()
}

// Reason is the status line text.
func Reason(status int) string {
	switch status {
	case 101:
		return "Switching Protocols"
	case 200:
		return "OK"
	case 204:
		return "No Content"
	case 304:
		return "Not Modified"
	case 400:
		return "Bad Request"
	case 401:
		return "Unauthorized"
	case 403:
		return "Forbidden"
	case 404:
		return "Not Found"
	case 405:
		return "Method Not Allowed"
	case 408:
		return "Request Timeout"
	case 413:
		return "Payload Too Large"
	case 415:
		return "Unsupported Media Type"
	case 426:
		return "Upgrade Required"
	case 429:
		return "Too Many Requests"
	case 431:
		return "Request Header Fields Too Large"
	case 500:
		return "Internal Server Error"
	case 501:
		return "Not Implemented"
	case 503:
		return "Service Unavailable"
	case 505:
		return "HTTP Version Not Supported"
	}
	return "Status"
}
