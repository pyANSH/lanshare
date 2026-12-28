// SPDX-License-Identifier: MIT

package core

import (
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"sync"
	"time"
)

// Server limits, as in Sources/LANShare/StreamServer.swift.
const (
	FirstPort      = 8080
	LastPort       = 8090
	MaxConnections = 64
	MaxViewers     = 16

	// A viewer whose socket has not taken a frame for this long is dropped.
	stalledAfter   = 20 * time.Second
	requestTimeout = 10 * time.Second
	closeTimeout   = 3 * time.Second
	housekeeping   = 2 * time.Second
)

// ServerConfig configures NewServer.
type ServerConfig struct {
	Router *Router
	Source VideoSource
	// Ports are tried in order; nil means 8080..8090.
	Ports []int
	// Host to listen on; "" means all interfaces, IPv4 and IPv6.
	Host string
	// MaxViewers defaults to 16.
	MaxViewers int
	Log        func(string)
	// OnMode, if set, sees every mode message a viewer sends (for tests).
	OnMode func(StreamMode)
}

// Server is the HTTP and WebSocket server on the LAN.
type Server struct {
	config         ServerConfig
	requestTimeout time.Duration

	mu        sync.Mutex // guards the fields below and every viewer's queue
	listener  net.Listener
	pending   map[net.Conn]bool
	viewers   map[*viewer]bool
	observer  int
	started   bool
	stopped   bool
	onViewers func(int)

	demandMu sync.Mutex // keeps SetDemand calls in order
	notifyMu sync.Mutex // keeps viewer count callbacks in order

	check chan struct{}
	done  chan struct{}
	wg    sync.WaitGroup
}

// viewer is one browser watching over a WebSocket.
type viewer struct {
	conn       net.Conn
	token      string
	queue      *ViewerQueue
	closed     bool
	closeFrame []byte // set when the server ends the connection
	wake       chan struct{}
	readDone   chan struct{}
}

func (v *viewer) signal() {
	select {
	case v.wake <- struct{}{}:
	default:
	}
}

// NewServer prepares a server; Start makes it listen.
func NewServer(config ServerConfig) *Server {
	if len(config.Ports) == 0 {
		for p := FirstPort; p <= LastPort; p++ {
			config.Ports = append(config.Ports, p)
		}
	}
	if config.MaxViewers <= 0 {
		config.MaxViewers = MaxViewers
	}
	if config.Log == nil {
		config.Log = func(string) {}
	}
	return &Server{
		config:         config,
		requestTimeout: requestTimeout,
		pending:        map[net.Conn]bool{},
		viewers:        map[*viewer]bool{},
		check:          make(chan struct{}, 1),
		done:           make(chan struct{}),
	}
}

func (s *Server) address(port int) string {
	return net.JoinHostPort(s.config.Host, strconv.Itoa(port))
}

// Start listens on the first free port and returns it.
func (s *Server) Start() (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.started {
		return 0, errors.New("server already started")
	}
	var lastErr error
	for _, port := range s.config.Ports {
		listener, err := net.Listen("tcp", s.address(port))
		if err != nil {
			lastErr = err
			continue
		}
		port = listener.Addr().(*net.TCPAddr).Port
		s.listener, s.started = listener, true
		// New password: every viewer of the old one must go. The observer may
		// run while the caller holds locks, so it only wakes the housekeeper.
		s.observer = s.config.Router.Passwords.AddObserver(func(Current) {
			select {
			case s.check <- struct{}{}:
			default:
			}
		})
		s.config.Source.SetOutput(s.deliver)
		s.wg.Add(2)
		go s.housekeeper()
		go s.acceptLoop(listener, port)
		return port, nil
	}
	return 0, fmt.Errorf("no free port among %v: %w", s.config.Ports, lastErr)
}

// Stop closes every connection and stops the capture demand. It does not close
// the video source.
func (s *Server) Stop() {
	s.mu.Lock()
	if !s.started || s.stopped {
		s.mu.Unlock()
		return
	}
	s.stopped = true
	close(s.done)
	s.listener.Close()
	s.config.Router.Passwords.RemoveObserver(s.observer)
	for conn := range s.pending {
		conn.Close()
	}
	for v := range s.viewers {
		s.closeLocked(v, 1001, "server_stopped")
	}
	s.mu.Unlock()
	s.viewersChanged()
	s.wg.Wait()
}

// ViewerCount is the number of connected viewers.
func (s *Server) ViewerCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.viewers)
}

// OnViewersChanged sets a callback for the viewer count. It must not call Stop.
func (s *Server) OnViewersChanged(f func(int)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.onViewers = f
}

func (s *Server) isStopped() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.stopped
}

func (s *Server) acceptLoop(listener net.Listener, port int) {
	defer s.wg.Done()
	for {
		conn, err := listener.Accept()
		if err != nil {
			if s.isStopped() {
				return
			}
			// Was working (e.g. the network changed): try the same port again.
			s.config.Log("server stopped (" + err.Error() + "), restarting")
			listener.Close()
			if listener = s.relisten(port); listener == nil {
				return
			}
			continue
		}
		s.mu.Lock()
		if s.stopped || len(s.pending)+len(s.viewers) >= MaxConnections {
			s.mu.Unlock()
			conn.Close()
			continue
		}
		s.pending[conn] = true
		s.wg.Add(1)
		s.mu.Unlock()
		go s.serve(conn)
	}
}

func (s *Server) relisten(port int) net.Listener {
	for {
		select {
		case <-s.done:
			return nil
		case <-time.After(2 * time.Second):
		}
		listener, err := net.Listen("tcp", s.address(port))
		if err != nil {
			s.config.Log("cannot listen: " + err.Error())
			continue
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.stopped {
			listener.Close()
			return nil
		}
		s.listener = listener
		return listener
	}
}

func (s *Server) forget(conn net.Conn) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.pending, conn)
}

// serve reads one request and answers it, or turns the connection into a viewer.
func (s *Server) serve(conn net.Conn) {
	defer s.wg.Done()
	// Slow or idle clients must send a whole request in time.
	conn.SetDeadline(time.Now().Add(s.requestTimeout))
	var buffer []byte
	chunk := make([]byte, 16*1024)
	for {
		n, err := conn.Read(chunk)
		buffer = append(buffer, chunk[:n]...)
		switch outcome := ParseRequest(buffer); outcome.Kind {
		case Incomplete:
			if err == nil {
				continue
			}
			s.forget(conn)
			conn.Close()
		case Invalid, TooLarge:
			s.respond(conn, Text(outcome.Status, Reason(outcome.Status)), true)
		case Complete:
			ip := ""
			if addr, ok := conn.RemoteAddr().(*net.TCPAddr); ok {
				ip = addr.IP.String()
			}
			switch result := s.config.Router.Route(outcome.Request, ip).(type) {
			case Upgrade:
				s.upgrade(conn, result, buffer[outcome.Consumed:])
			case Respond:
				s.respond(conn, result.Response, outcome.Request.Method != "HEAD")
			}
		}
		return
	}
}

func (s *Server) respond(conn net.Conn, response Response, includeBody bool) {
	defer s.forget(conn)
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(requestTimeout))
	if _, err := conn.Write(response.Serialize(includeBody)); err != nil {
		return
	}
	// Closing with unread input would reset the connection and could lose the
	// answer: finish sending, then drain for a moment.
	if tcp, ok := conn.(*net.TCPConn); ok {
		tcp.CloseWrite()
		conn.SetReadDeadline(time.Now().Add(time.Second))
		io.Copy(io.Discard, io.LimitReader(conn, 64*1024))
	}
}

func (s *Server) upgrade(conn net.Conn, result Upgrade, leftover []byte) {
	w, h := s.config.Source.Size()
	v := &viewer{
		conn:     conn,
		token:    result.Token,
		queue:    NewViewerQueue(),
		wake:     make(chan struct{}, 1),
		readDone: make(chan struct{}),
	}
	v.queue.PushControl(EncodeText(Hello(w, h, CodecString(w, h))))

	s.mu.Lock()
	if s.stopped {
		delete(s.pending, conn)
		s.mu.Unlock()
		conn.Close()
		return
	}
	if len(s.viewers) >= s.config.MaxViewers {
		s.mu.Unlock()
		s.respond(conn, JSON(503, map[string]any{"error": "too_many_viewers"}), true)
		return
	}
	delete(s.pending, conn)
	s.viewers[v] = true
	conn.SetDeadline(time.Time{})
	s.wg.Add(2)
	s.mu.Unlock()

	go s.write(v, result.Response.Serialize(true))
	go s.read(v, append([]byte{}, leftover...))
	s.viewersChanged()
	s.config.Source.RequestKeyFrame()
}

// write is the only goroutine writing to a viewer's socket.
func (s *Server) write(v *viewer, message []byte) {
	defer s.wg.Done()
	defer v.conn.Close()
	for {
		if message != nil {
			s.mu.Lock()
			// closeLocked has set a shorter deadline; keep it.
			if !v.closed {
				v.conn.SetWriteDeadline(time.Now().Add(stalledAfter))
			}
			s.mu.Unlock()
			if _, err := v.conn.Write(message); err != nil {
				s.drop(v)
				return
			}
		}
		s.mu.Lock()
		closed, closeFrame := v.closed, v.closeFrame
		message = nil
		if !closed {
			message, _ = v.queue.PopFirst()
		}
		s.mu.Unlock()
		if closed {
			if closeFrame == nil {
				return // dropped
			}
			if _, err := v.conn.Write(closeFrame); err != nil {
				return
			}
			if tcp, ok := v.conn.(*net.TCPConn); ok {
				tcp.CloseWrite()
			}
			<-v.readDone // the reader's deadline bounds this
			return
		}
		if message == nil {
			<-v.wake
		}
	}
}

func (s *Server) read(v *viewer, inbox []byte) {
	defer s.wg.Done()
	defer close(v.readDone)
	chunk := make([]byte, 64*1024)
	var err error
	for {
		for {
			s.mu.Lock()
			closed := v.closed
			s.mu.Unlock()
			if closed {
				inbox = inbox[:0]
				break
			}
			frame, used, status := DecodeFrame(inbox, true, MaxClientPayload)
			if status == DecodeIncomplete {
				break
			}
			if status == DecodeProtocolError {
				s.close(v, 1002, "protocol_error")
				continue
			}
			inbox = inbox[used:]
			s.handle(v, frame)
		}
		if err != nil {
			s.drop(v)
			return
		}
		var n int
		n, err = v.conn.Read(chunk)
		inbox = append(inbox, chunk[:n]...)
	}
}

func (s *Server) handle(v *viewer, frame Frame) {
	switch frame.Opcode {
	case OpText:
		mode, ok := ParseMode(string(frame.Payload))
		if !ok {
			return
		}
		if s.config.OnMode != nil {
			s.config.OnMode(mode)
		}
		s.mu.Lock()
		needKey := v.queue.SetMode(mode)
		s.mu.Unlock()
		if needKey {
			s.config.Source.RequestKeyFrame()
		}
		s.updateDemand()
	case OpPing:
		s.mu.Lock()
		v.queue.PushControl(EncodeFrame(OpPong, frame.Payload))
		full := v.queue.Len() > MaxMessages*2
		s.mu.Unlock()
		if full { // pings faster than they can be answered
			s.drop(v)
			return
		}
		v.signal()
	case OpClose:
		s.close(v, 1000, "")
	}
}

// close sends a close frame, then ends the connection.
func (s *Server) close(v *viewer, code uint16, reason string) {
	s.mu.Lock()
	changed := s.closeLocked(v, code, reason)
	s.mu.Unlock()
	if changed {
		s.viewersChanged()
	}
}

func (s *Server) closeLocked(v *viewer, code uint16, reason string) bool {
	if v.closed {
		return false
	}
	v.closed = true
	v.closeFrame = EncodeClose(code, reason)
	// Do not wait forever for a client that stopped reading.
	v.conn.SetDeadline(time.Now().Add(closeTimeout))
	delete(s.viewers, v)
	v.signal()
	return true
}

func (s *Server) drop(v *viewer) {
	s.mu.Lock()
	if v.closed {
		s.mu.Unlock()
		return
	}
	v.closed = true
	delete(s.viewers, v)
	s.mu.Unlock()
	v.conn.Close()
	v.signal()
	s.viewersChanged()
}

func (s *Server) viewersChanged() {
	s.updateDemand()
	s.notifyMu.Lock()
	defer s.notifyMu.Unlock()
	s.mu.Lock()
	count, f := len(s.viewers), s.onViewers
	s.mu.Unlock()
	if f != nil {
		f(count)
	}
}

// updateDemand asks for the union of the viewers' modes.
func (s *Server) updateDemand() {
	s.demandMu.Lock()
	defer s.demandMu.Unlock()
	var h264, jpeg bool
	s.mu.Lock()
	for v := range s.viewers {
		switch v.queue.Mode() {
		case ModeH264:
			h264 = true
		case ModeJPEG:
			jpeg = true
		}
	}
	s.mu.Unlock()
	s.config.Source.SetDemand(h264, jpeg)
}

func (s *Server) housekeeper() {
	defer s.wg.Done()
	ticker := time.NewTicker(housekeeping)
	defer ticker.Stop()
	for {
		select {
		case <-s.done:
			return
		case <-ticker.C:
		case <-s.check:
		}
		s.checkViewers()
	}
}

// checkViewers ends viewers whose session is gone (new password, log out).
func (s *Server) checkViewers() {
	s.mu.Lock()
	viewers := make([]*viewer, 0, len(s.viewers))
	for v := range s.viewers {
		viewers = append(viewers, v)
	}
	s.mu.Unlock()
	needKey := false
	for _, v := range viewers {
		if !s.config.Router.IsSessionValid(v.token) {
			s.close(v, 4001, "session_ended")
			continue
		}
		s.mu.Lock()
		if !v.closed && v.queue.Mode() == ModeH264 && v.queue.WaitingForKey() {
			needKey = true
		}
		s.mu.Unlock()
	}
	if needKey {
		s.config.Source.RequestKeyFrame()
	}
}

func (s *Server) deliver(output StreamOutput) {
	needKey := false
	s.mu.Lock()
	for v := range s.viewers {
		if output.Kind == OutputH264 {
			if v.queue.OfferH264(output.Key, output.Timestamp, output.Payload, output.Config) {
				needKey = true
			}
		} else {
			v.queue.OfferJPEG(output.Timestamp, output.Payload)
		}
		v.signal()
	}
	s.mu.Unlock()
	if needKey {
		s.config.Source.RequestKeyFrame()
	}
}
