// SPDX-License-Identifier: MIT

package core

import (
	"bufio"
	"bytes"
	"io"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"
)

type fakeSource struct {
	mu     sync.Mutex
	demand [2]bool
	keys   int
	out    func(StreamOutput)
}

func (f *fakeSource) Size() (int, int) { return 640, 360 }
func (f *fakeSource) Close()           {}
func (f *fakeSource) SetDemand(h264, jpeg bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.demand = [2]bool{h264, jpeg}
}
func (f *fakeSource) RequestKeyFrame() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.keys++
}
func (f *fakeSource) SetOutput(out func(StreamOutput)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.out = out
}
func (f *fakeSource) emit(o StreamOutput) {
	f.mu.Lock()
	out := f.out
	f.mu.Unlock()
	out(o)
}
func (f *fakeSource) state() ([2]bool, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.demand, f.keys
}

type harness struct {
	t      *testing.T
	server *Server
	source *fakeSource
	pm     *PasswordManager
	clock  *testClock
	addr   string
}

func startServer(t *testing.T, change func(*ServerConfig, *Server)) *harness {
	t.Helper()
	clock := newClock()
	pm := NewPasswordManager(clock.Now)
	web := fstest.MapFS{"index.html": {Data: []byte("page")}}
	source := &fakeSource{}
	config := ServerConfig{
		Router: NewRouter(pm, NewSessionStore(), NewRateLimiter(clock.Now), web),
		Source: source, Ports: []int{0}, Host: "127.0.0.1",
	}
	server := NewServer(config)
	if change != nil {
		change(&server.config, server)
	}
	port, err := server.Start()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(server.Stop)
	return &harness{t, server, source, pm, clock, "127.0.0.1:" + strconv.Itoa(port)}
}

func (h *harness) dial() net.Conn {
	h.t.Helper()
	conn, err := net.Dial("tcp", h.addr)
	if err != nil {
		h.t.Fatal(err)
	}
	conn.SetDeadline(time.Now().Add(10 * time.Second))
	h.t.Cleanup(func() { conn.Close() })
	return conn
}

// raw sends bytes and returns everything until the server closes.
func (h *harness) raw(request string) string {
	h.t.Helper()
	conn := h.dial()
	if _, err := io.WriteString(conn, request); err != nil {
		h.t.Fatal(err)
	}
	data, err := io.ReadAll(conn)
	if err != nil {
		h.t.Fatal(err)
	}
	return string(data)
}

func (h *harness) login() string {
	h.t.Helper()
	body := `{"password":"` + h.pm.Current().Password + `"}`
	res, err := http.Post("http://"+h.addr+"/api/login", "application/json", strings.NewReader(body))
	if err != nil {
		h.t.Fatal(err)
	}
	res.Body.Close()
	equal(h.t, res.StatusCode, 204)
	cookies := res.Cookies()
	if len(cookies) != 1 || cookies[0].Name != CookieName {
		h.t.Fatalf("cookies %v", cookies)
	}
	return cookies[0].Value
}

type wsClient struct {
	t    *testing.T
	conn net.Conn
	r    *bufio.Reader
}

func (h *harness) upgradeRequest(token string) string {
	return "GET /ws HTTP/1.1\r\nHost: " + h.addr + "\r\nOrigin: http://" + h.addr +
		"\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Version: 13\r\n" +
		"Sec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\nCookie: " + CookieName + "=" + token + "\r\n\r\n"
}

// connect upgrades, optionally sending bytes in the same write, and reads hello.
func (h *harness) connect(token string, extra ...byte) *wsClient {
	h.t.Helper()
	conn := h.dial()
	if _, err := conn.Write(append([]byte(h.upgradeRequest(token)), extra...)); err != nil {
		h.t.Fatal(err)
	}
	r := bufio.NewReader(conn)
	res, err := http.ReadResponse(r, nil)
	if err != nil {
		h.t.Fatal(err)
	}
	equal(h.t, res.StatusCode, 101)
	equal(h.t, res.Header.Get("Sec-WebSocket-Accept"), "s3pPLMBiTxaQ9kYGzzhZRbK+xOo=")
	c := &wsClient{h.t, conn, r}
	hello := c.next()
	equal(h.t, hello.Opcode, OpText)
	equal(h.t, string(hello.Payload), `{"codec":"avc1.640028","height":360,"type":"hello","width":640}`)
	return c
}

// next reads one server frame.
func (c *wsClient) next() Frame {
	c.t.Helper()
	var buf []byte
	for {
		f, _, status := DecodeFrame(buf, false, 1<<24)
		if status == DecodedFrame {
			return f
		}
		if status == DecodeProtocolError {
			c.t.Fatal("protocol error from server")
		}
		b, err := c.r.ReadByte()
		if err != nil {
			c.t.Fatalf("read: %v", err)
		}
		buf = append(buf, b)
	}
}

func (c *wsClient) send(opcode Opcode, payload string) {
	c.t.Helper()
	if _, err := c.conn.Write(EncodeMaskedFrame(opcode, []byte(payload), [4]byte{1, 2, 3, 4})); err != nil {
		c.t.Fatal(err)
	}
}

func (c *wsClient) video() (FrameType, uint64, []byte) {
	c.t.Helper()
	f := c.next()
	equal(c.t, f.Opcode, OpBinary)
	typ, ts, payload, ok := DecodeFrameHeader(f.Payload)
	equal(c.t, ok, true)
	return typ, ts, payload
}

func (c *wsClient) closed(code uint16, reason string) {
	c.t.Helper()
	f := c.next()
	gotCode, gotReason, ok := f.CloseCode()
	equal(c.t, ok, true, f.Opcode)
	equal(c.t, gotCode, code)
	equal(c.t, gotReason, reason)
	if _, err := c.r.ReadByte(); err != io.EOF {
		c.t.Errorf("after close: %v, want EOF", err)
	}
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for range 500 {
		if ok() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("never: " + what)
}

func (h *harness) demand(h264, jpeg bool) {
	h.t.Helper()
	eventually(h.t, "demand", func() bool { d, _ := h.source.state(); return d == [2]bool{h264, jpeg} })
}

func TestServerHTTP(t *testing.T) {
	h := startServer(t, nil)
	equal(t, h.raw("GET /api/status HTTP/1.1\r\nHost: x\r\n\r\n"),
		"HTTP/1.1 200 OK\r\nContent-Type: application/json; charset=utf-8\r\nCache-Control: no-store\r\nContent-Length: 40\r\nConnection: close\r\n\r\n{\"authenticated\":false,\"expiresAt\":null}")
	equal(t, strings.HasSuffix(h.raw("HEAD / HTTP/1.1\r\n\r\n"), "Content-Length: 4\r\nConnection: close\r\n\r\n"), true)
	equal(t, strings.HasSuffix(h.raw("GET / HTTP/1.1\r\n\r\n"), "\r\n\r\npage"), true)
	for request, status := range map[string]string{
		"nonsense\r\n\r\n": "400 Bad Request",
		"GET / HTTP/1.1\r\nX: " + strings.Repeat("a", 40000):                                   "431 Request Header Fields Too Large",
		"POST /api/login HTTP/1.1\r\nContent-Length: 9000\r\n\r\n" + strings.Repeat("b", 9000): "413 Payload Too Large",
		"GET / HTTP/2.0\r\n\r\n": "505 HTTP Version Not Supported",
	} {
		got := h.raw(request)
		equal(t, strings.HasPrefix(got, "HTTP/1.1 "+status+"\r\n"), true, status, got)
	}
	equal(t, strings.HasPrefix(h.raw(h.upgradeRequest("nope")), "HTTP/1.1 401 Unauthorized"), true)
}

func TestServerIdleClientIsCutOff(t *testing.T) {
	h := startServer(t, func(_ *ServerConfig, s *Server) { s.requestTimeout = 100 * time.Millisecond })
	start := time.Now()
	equal(t, h.raw("GET / HT"), "")
	if time.Since(start) > 5*time.Second {
		t.Error("too slow")
	}
}

func TestServerStreamsModesAndDemand(t *testing.T) {
	var modes []StreamMode
	var counts []int
	var mu sync.Mutex
	h := startServer(t, func(c *ServerConfig, _ *Server) {
		c.OnMode = func(m StreamMode) { mu.Lock(); modes = append(modes, m); mu.Unlock() }
	})
	h.server.OnViewersChanged(func(n int) { mu.Lock(); counts = append(counts, n); mu.Unlock() })
	token := h.login()
	a := h.connect(token)
	h.demand(true, false)
	eventually(t, "key frame request for a new viewer", func() bool { _, keys := h.source.state(); return keys > 0 })
	equal(t, h.server.ViewerCount(), 1)

	// H.264: a delta before any key frame is skipped; config precedes the key.
	h.source.emit(StreamOutput{Kind: OutputH264, Timestamp: 1, Payload: []byte("early")})
	h.source.emit(StreamOutput{Kind: OutputH264, Key: true, Timestamp: 2, Payload: []byte("key"), Config: []byte("cfg")})
	h.source.emit(StreamOutput{Kind: OutputH264, Timestamp: 3, Payload: []byte("delta")})
	for _, want := range []struct {
		typ     FrameType
		ts      uint64
		payload string
	}{{FrameConfig, 2, "cfg"}, {FrameKey, 2, "key"}, {FrameDelta, 3, "delta"}} {
		typ, ts, payload := a.video()
		equal(t, typ, want.typ)
		equal(t, ts, want.ts)
		equal(t, string(payload), want.payload)
	}

	// A second viewer asking for JPEG: demand is the union.
	b := h.connect(token)
	b.send(OpText, `{"type":"mode","mode":"jpeg"}`)
	h.demand(true, true)
	h.source.emit(StreamOutput{Kind: OutputJPEG, Timestamp: 4, Payload: []byte("jpg")})
	typ, _, payload := b.video()
	equal(t, typ, FrameJPEG)
	equal(t, string(payload), "jpg")

	b.send(OpPing, "yo")
	pong := b.next()
	equal(t, pong.Opcode, OpPong)
	equal(t, string(pong.Payload), "yo")

	// Back to H.264: a key frame is requested and the config sent again.
	_, before := h.source.state()
	b.send(OpText, `{"type":"mode","mode":"h264"}`)
	h.demand(true, false)
	eventually(t, "key frame request after mode switch", func() bool { _, keys := h.source.state(); return keys > before })
	h.source.emit(StreamOutput{Kind: OutputH264, Key: true, Timestamp: 5, Payload: []byte("key2"), Config: []byte("cfg")})
	typ, _, _ = b.video()
	equal(t, typ, FrameConfig)

	a.send(OpClose, "")
	a.video() // the key frame emitted above may come first
	a.conn.Close()
	b.conn.Close()
	h.demand(false, false)
	eventually(t, "count 0", func() bool { return h.server.ViewerCount() == 0 })
	mu.Lock()
	defer mu.Unlock()
	if !slices.Equal(modes, []StreamMode{ModeJPEG, ModeH264}) {
		t.Errorf("modes %v", modes)
	}
	equal(t, counts[len(counts)-1], 0)
	equal(t, slices.Max(counts), 2)
}

func TestServerProcessesBytesSentWithTheUpgrade(t *testing.T) {
	h := startServer(t, nil)
	h.connect(h.login(), EncodeMaskedFrame(OpText, []byte(`{"type":"mode","mode":"jpeg"}`), [4]byte{5, 6, 7, 8})...)
	h.demand(false, true)
}

func TestServerClientCloseAndProtocolError(t *testing.T) {
	h := startServer(t, nil)
	token := h.login()
	a := h.connect(token)
	a.send(OpClose, "")
	a.closed(1000, "")
	b := h.connect(token)
	b.conn.Write(EncodeText("unmasked"))
	b.closed(1002, "protocol_error")
	eventually(t, "count 0", func() bool { return h.server.ViewerCount() == 0 })
}

func TestServerRenewClosesViewersWith4001(t *testing.T) {
	h := startServer(t, nil)
	token := h.login()
	a, b := h.connect(token), h.connect(token)
	h.pm.Renew()
	a.closed(4001, "session_ended")
	b.closed(4001, "session_ended")
	h.demand(false, false)
	equal(t, strings.HasPrefix(h.raw(h.upgradeRequest(token)), "HTTP/1.1 401 "), true)
}

func TestServerExpiryClosesViewers(t *testing.T) {
	h := startServer(t, nil)
	a := h.connect(h.login())
	h.clock.advance(24 * time.Hour) // noticed by the 2 s housekeeping
	a.closed(4001, "session_ended")
}

func TestServerMaxViewers(t *testing.T) {
	h := startServer(t, nil)
	token := h.login()
	var clients []*wsClient
	for range MaxViewers {
		clients = append(clients, h.connect(token))
	}
	got := h.raw(h.upgradeRequest(token))
	equal(t, strings.HasPrefix(got, "HTTP/1.1 503 Service Unavailable\r\n"), true, got)
	equal(t, strings.HasSuffix(got, `{"error":"too_many_viewers"}`), true, got)
	clients[0].conn.Close()
	eventually(t, "a slot", func() bool { return h.server.ViewerCount() == MaxViewers-1 })
	h.connect(token)
}

func TestServerSlowViewerDoesNotBlockOthers(t *testing.T) {
	h := startServer(t, nil)
	token := h.login()
	h.connect(token) // never reads
	fast := h.connect(token)
	big := bytes.Repeat([]byte{7}, 1<<20)
	for i := range 40 {
		h.source.emit(StreamOutput{Kind: OutputH264, Key: true, Timestamp: uint64(i), Payload: big, Config: []byte("c")})
		for {
			typ, ts, _ := fast.video()
			if typ == FrameKey && ts == uint64(i) {
				break
			}
		}
	}
}

func TestServerStopSays1001(t *testing.T) {
	h := startServer(t, nil)
	a := h.connect(h.login())
	stopped := make(chan struct{})
	go func() { h.server.Stop(); close(stopped) }()
	a.closed(1001, "server_stopped")
	a.conn.Close()
	select {
	case <-stopped:
	case <-time.After(5 * time.Second):
		t.Fatal("Stop hangs")
	}
	h.demand(false, false)
	if _, err := net.DialTimeout("tcp", h.addr, time.Second); err == nil {
		t.Error("still listening")
	}
}

func TestServerPortFallback(t *testing.T) {
	busy, err := net.Listen("tcp", ":0")
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close()
	probe, err := net.Listen("tcp", ":0")
	if err != nil {
		t.Fatal(err)
	}
	taken, free := busy.Addr().(*net.TCPAddr).Port, probe.Addr().(*net.TCPAddr).Port
	probe.Close()

	newServer := func(ports ...int) *Server {
		pm := NewPasswordManager(nil)
		return NewServer(ServerConfig{Router: NewRouter(pm, NewSessionStore(), NewRateLimiter(nil), nil), Source: &fakeSource{}, Ports: ports})
	}
	s := newServer(taken, free)
	port, err := s.Start()
	if err != nil {
		t.Fatal(err)
	}
	defer s.Stop()
	equal(t, port, free)
	// All interfaces, IPv4 and IPv6.
	conn, err := net.Dial("tcp4", "127.0.0.1:"+strconv.Itoa(port))
	if err != nil {
		t.Fatal(err)
	}
	conn.Close()

	if _, err := newServer(taken).Start(); err == nil {
		t.Error("expected an error when every port is busy")
	}
}

func TestServerDefaultPorts(t *testing.T) {
	s := NewServer(ServerConfig{})
	equal(t, len(s.config.Ports), 11)
	equal(t, s.config.Ports[0], 8080)
	equal(t, s.config.Ports[10], 8090)
	equal(t, s.config.MaxViewers, 16)
}
