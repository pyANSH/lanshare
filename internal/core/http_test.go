// SPDX-License-Identifier: MIT

package core

import (
	"maps"
	"strings"
	"testing"
)

func parse(raw string) Outcome { return ParseRequest([]byte(raw)) }

func TestParsesRequestLineHeadersAndBody(t *testing.T) {
	raw := "POST /api/login?x=1 HTTP/1.1\r\nHost: 192.168.1.10:8080\r\ncontent-type: application/json\r\nCONTENT-LENGTH: 26\r\nCookie: a=1; lanshare_session=abc\r\n\r\n{\"password\":\"maple-river\"}"
	o := parse(raw)
	equal(t, o.Kind, Complete)
	equal(t, o.Consumed, len(raw))
	r := o.Request
	equal(t, r.Method, "POST")
	equal(t, r.Path, "/api/login")
	equal(t, r.Query, "x=1")
	equal(t, r.Version, "HTTP/1.1")
	ct, _ := r.Header("Content-Type")
	equal(t, ct, "application/json")
	host, _ := r.Header("host")
	equal(t, host, "192.168.1.10:8080")
	equal(t, string(r.Body), `{"password":"maple-river"}`)
	equal(t, r.Cookies()["lanshare_session"], "abc")
	equal(t, r.Cookies()["a"], "1")
}

func TestIncompleteHeadersAndBody(t *testing.T) {
	equal(t, parse("GET / HTTP/1.1\r\nHost: x\r\n").Kind, Incomplete)
	equal(t, parse("POST /api/login HTTP/1.1\r\nContent-Length: 10\r\n\r\nabc").Kind, Incomplete)
}

func TestPipelinedLeftoverIsNotConsumed(t *testing.T) {
	first := "GET /ws HTTP/1.1\r\nHost: x\r\n\r\n"
	o := parse(first + "\x81\x05")
	equal(t, o.Kind, Complete)
	equal(t, o.Consumed, len(first))
}

func TestLimits(t *testing.T) {
	long := "GET / HTTP/1.1\r\nX: " + strings.Repeat("a", 17*1024)
	for _, raw := range []string{long + "\r\n\r\n", long} {
		o := parse(raw)
		equal(t, o.Kind, TooLarge)
		equal(t, o.Status, 431)
	}
	o := parse("POST / HTTP/1.1\r\nContent-Length: 4097\r\n\r\n")
	equal(t, o.Kind, TooLarge)
	equal(t, o.Status, 413)
	o = parse("POST / HTTP/1.1\r\nContent-Length: 4096\r\n\r\n" + strings.Repeat("b", 4096))
	equal(t, o.Kind, Complete)
	equal(t, len(o.Request.Body), 4096)
}

func TestRejectsMalformedRequests(t *testing.T) {
	for _, raw := range []string{"GET /\r\n\r\n", "get / HTTP/1.1\r\n\r\n", "GET / HTTP/1.1\r\nNoColon\r\n\r\n",
		"GET example.com HTTP/1.1\r\n\r\n", "POST / HTTP/1.1\r\nContent-Length: -1\r\n\r\n",
		"POST / HTTP/1.1\r\nContent-Length: 1\r\nContent-Length: 2\r\n\r\nab", "GET / HTTP/1.1\r\nBad Name: x\r\n\r\n",
		"POST / HTTP/1.1\r\nContent-Length: 99999999999\r\n\r\n"} {
		equal(t, parse(raw).Kind, Invalid, raw)
	}
	equal(t, parse("GET / HTTP/2.0\r\n\r\n").Status, 505)
	equal(t, parse("POST / HTTP/1.1\r\nTransfer-Encoding: chunked\r\n\r\n").Status, 501)
}

func TestCookieParser(t *testing.T) {
	c := ParseCookies(` a=1;b = 2 ; lanshare_session="q"; empty=; junk; a=dup`)
	want := map[string]string{"a": "1", "b": "2", "lanshare_session": "q", "empty": ""}
	if !maps.Equal(c, want) {
		t.Errorf("cookies %v", c)
	}
	equal(t, len(ParseCookies("")), 0)
	r := request("GET", "/", "", [2]string{"Cookie", "x=1"}, [2]string{"cookie", "y=2"})
	if !maps.Equal(r.Cookies(), map[string]string{"x": "1", "y": "2"}) {
		t.Errorf("cookies %v", r.Cookies())
	}
}

func TestResponseSerializer(t *testing.T) {
	r := Response{Status: 200, Headers: [][2]string{{"Content-Type", "text/plain"}}, Body: []byte("hi")}
	equal(t, string(r.Serialize(true)), "HTTP/1.1 200 OK\r\nContent-Type: text/plain\r\nContent-Length: 2\r\nConnection: close\r\n\r\nhi")
	equal(t, string(r.Serialize(false)), "HTTP/1.1 200 OK\r\nContent-Type: text/plain\r\nContent-Length: 2\r\nConnection: close\r\n\r\n")
	noContent := Response{Status: 204, Headers: [][2]string{{"Set-Cookie", "a=b"}}}
	equal(t, string(noContent.Serialize(true)), "HTTP/1.1 204 No Content\r\nSet-Cookie: a=b\r\nConnection: close\r\n\r\n")
	injected := Response{Status: 200, Headers: [][2]string{{"X", "a\r\nEvil: 1"}}}
	equal(t, strings.Contains(string(injected.Serialize(true)), "\r\nEvil"), false)
	j := JSON(429, map[string]any{"error": "rate_limited", "retryAfter": 12}, [2]string{"Retry-After", "12"})
	equal(t, string(j.Body), `{"error":"rate_limited","retryAfter":12}`)
	retry, _ := j.Header("retry-after")
	equal(t, retry, "12")
}
