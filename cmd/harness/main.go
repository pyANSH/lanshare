// SPDX-License-Identifier: MIT

// Command harness runs the real server, router and web page with files instead
// of a screen capture, for e2e/browser.test.js. It is the Go counterpart of
// e2e/harness.swift and is not shipped.
//
// HARNESS_PORT (8080) serves the app, HARNESS_CONTROL_PORT (8081) controls the
// test: /password, /renew, /advance?seconds, /modes. H264_FILE is Annex B with
// access unit delimiters, JPEG_FILE one image. WEB_DIR overrides the embedded page.
package main

import (
	"errors"
	"flag"
	"io/fs"
	"log"
	"net"
	"os"
	"os/signal"
	"strconv"
	"sync"
	"syscall"
	"time"

	"lanshare"
	"lanshare/internal/core"
)

const frameInterval = 100 * time.Millisecond

type unit struct {
	key  bool
	data []byte
}

// loadH264 turns Annex B (with access unit delimiters) into avcC and AVCC units.
func loadH264(b []byte) (config []byte, units []unit, err error) {
	type start struct{ at, body int }
	var starts []start
	for i := 0; i+3 <= len(b); {
		if b[i] == 0 && b[i+1] == 0 && b[i+2] == 1 {
			at := i
			if i > 0 && b[i-1] == 0 {
				at--
			}
			starts = append(starts, start{at, i + 3})
			i += 3
		} else {
			i++
		}
	}
	var sps, pps [][]byte
	var current unit
	flush := func() {
		if len(current.data) > 0 {
			units = append(units, current)
		}
		current = unit{}
	}
	for n, s := range starts {
		end := len(b)
		if n+1 < len(starts) {
			end = starts[n+1].at
		}
		if s.body >= end {
			continue
		}
		nal := b[s.body:end]
		switch nal[0] & 0x1F {
		case 9:
			flush()
		case 7:
			if sps == nil {
				sps = [][]byte{nal}
			}
		case 8:
			if pps == nil {
				pps = [][]byte{nal}
			}
		default:
			current.key = current.key || nal[0]&0x1F == 5
			l := len(nal)
			current.data = append(current.data, byte(l>>24), byte(l>>16), byte(l>>8), byte(l))
			current.data = append(current.data, nal...)
		}
	}
	flush()
	config = core.BuildAVCConfig(sps, pps)
	if config == nil || len(units) == 0 {
		return nil, nil, errors.New("not an H.264 Annex B stream with SPS, PPS and pictures")
	}
	return config, units, nil
}

// fileSource plays the files at 10 frames per second while there is demand.
type fileSource struct {
	config []byte
	units  []unit
	jpeg   []byte

	mu         sync.Mutex
	out        func(core.StreamOutput)
	h264, mjpg bool
	index      int
	timestamp  uint64
	done       chan struct{}
	once       sync.Once
}

func newFileSource(config []byte, units []unit, jpeg []byte) *fileSource {
	return &fileSource{config: config, units: units, jpeg: jpeg, timestamp: 1, done: make(chan struct{})}
}

func (s *fileSource) Size() (int, int) { return 640, 360 }

func (s *fileSource) SetDemand(h264, jpeg bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.h264, s.mjpg = h264, jpeg
}

// RequestKeyFrame starts the file again: its first picture is a key frame.
func (s *fileSource) RequestKeyFrame() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.index = 0
}

func (s *fileSource) SetOutput(out func(core.StreamOutput)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.out = out
}

func (s *fileSource) Close() { s.once.Do(func() { close(s.done) }) }

// tick emits one picture for each demanded encoding.
func (s *fileSource) tick() {
	s.mu.Lock()
	out := s.out
	var outputs []core.StreamOutput
	if s.h264 {
		u := s.units[s.index%len(s.units)]
		o := core.StreamOutput{Kind: core.OutputH264, Key: u.key, Timestamp: s.timestamp, Payload: u.data}
		if u.key {
			o.Config = s.config
		}
		outputs = append(outputs, o)
		s.index++
	}
	if s.mjpg {
		outputs = append(outputs, core.StreamOutput{Kind: core.OutputJPEG, Timestamp: s.timestamp, Payload: s.jpeg})
	}
	s.timestamp += uint64(frameInterval.Microseconds())
	s.mu.Unlock()
	if out != nil {
		for _, o := range outputs {
			out(o)
		}
	}
}

func (s *fileSource) run() {
	ticker := time.NewTicker(frameInterval)
	defer ticker.Stop()
	for {
		select {
		case <-s.done:
			return
		case <-ticker.C:
			s.tick()
		}
	}
}

// control is the test side channel.
type control struct {
	passwords *core.PasswordManager

	mu     sync.Mutex
	offset time.Duration
	modes  []core.StreamMode
}

func (c *control) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return time.Now().Round(0).Add(c.offset)
}

func (c *control) sawMode(m core.StreamMode) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.modes = append(c.modes, m)
}

func (c *control) handle(req core.Request) core.Response {
	body := map[string]any{}
	switch req.Path {
	case "/renew":
		c.passwords.Renew()
	case "/advance":
		seconds, _ := strconv.ParseFloat(req.Query, 64)
		c.mu.Lock()
		c.offset += time.Duration(seconds * float64(time.Second))
		c.mu.Unlock()
	case "/modes":
		c.mu.Lock()
		body["modes"] = append([]core.StreamMode{}, c.modes...)
		c.modes = nil
		c.mu.Unlock()
	}
	body["password"] = c.passwords.Current().Password
	return core.JSON(200, body)
}

func (c *control) serve(listener net.Listener) {
	for {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		go func() {
			defer conn.Close()
			conn.SetDeadline(time.Now().Add(10 * time.Second))
			var buffer []byte
			chunk := make([]byte, 4096)
			for {
				n, err := conn.Read(chunk)
				buffer = append(buffer, chunk[:n]...)
				outcome := core.ParseRequest(buffer)
				if outcome.Kind == core.Complete {
					conn.Write(c.handle(outcome.Request).Serialize(true))
					return
				}
				if outcome.Kind != core.Incomplete || err != nil {
					return
				}
			}
		}()
	}
}

type harness struct {
	server   *core.Server
	source   *fileSource
	control  net.Listener
	appPort  int
	ctrlPort int
}

func (h *harness) stop() {
	h.control.Close()
	h.server.Stop()
	h.source.Close()
}

func start(appPort, controlPort int, web fs.FS, h264, jpeg []byte) (*harness, error) {
	config, units, err := loadH264(h264)
	if err != nil {
		return nil, err
	}
	c := &control{}
	c.passwords = core.NewPasswordManager(c.now)
	router := core.NewRouter(c.passwords, core.NewSessionStore(), core.NewRateLimiter(c.now), web)
	source := newFileSource(config, units, jpeg)
	server := core.NewServer(core.ServerConfig{Router: router, Source: source, Ports: []int{appPort},
		OnMode: c.sawMode, Log: func(m string) { log.Print(m) }})
	port, err := server.Start()
	if err != nil {
		return nil, err
	}
	listener, err := net.Listen("tcp", ":"+strconv.Itoa(controlPort))
	if err != nil {
		server.Stop()
		return nil, err
	}
	go source.run()
	go c.serve(listener)
	return &harness{server, source, listener, port, listener.Addr().(*net.TCPAddr).Port}, nil
}

func envPort(name string, fallback int) int {
	if n, err := strconv.Atoi(os.Getenv(name)); err == nil {
		return n
	}
	return fallback
}

func main() {
	port := flag.Int("port", envPort("HARNESS_PORT", 8080), "app port")
	controlPort := flag.Int("control-port", envPort("HARNESS_CONTROL_PORT", 8081), "test control port")
	flag.Parse()

	h264, err := os.ReadFile(os.Getenv("H264_FILE"))
	if err != nil {
		log.Fatal("H264_FILE: ", err)
	}
	jpeg, err := os.ReadFile(os.Getenv("JPEG_FILE"))
	if err != nil {
		log.Fatal("JPEG_FILE: ", err)
	}
	web := lanshare.WebFS()
	if dir := os.Getenv("WEB_DIR"); dir != "" {
		web = os.DirFS(dir)
	}
	h, err := start(*port, *controlPort, web, h264, jpeg)
	if err != nil {
		log.Fatal(err)
	}
	log.Printf("harness: app on %d, control on %d", h.appPort, h.ctrlPort)
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM)
	<-signals
	h.stop()
}
