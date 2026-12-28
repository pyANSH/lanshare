// SPDX-License-Identifier: MIT

package main

import (
	"fmt"
	"io/fs"
	"net"
	"os"
	"strconv"
	"sync"
	"time"

	"lanshare/internal/core"
)

// renewCheck bounds how late an expired password is renewed, also after the
// computer slept.
const renewCheck = 30 * time.Second

type appConfig struct {
	Ports []int // nil: 8080..8090
	Host  string
	// PasswordFile, for tests only, gets the password on start and each renew.
	PasswordFile string
	Web          fs.FS
	Clock        func() time.Time
	// Open starts the screen capture; onError follows its state.
	Open func(onError func(error)) (core.VideoSource, error)
	Log  func(string)
	// Changed is called after anything the tray shows has changed. It must not
	// block.
	Changed func()
}

// app is LANShare without its user interface.
type app struct {
	config    appConfig
	passwords *core.PasswordManager
	server    *core.Server
	source    core.VideoSource
	port      int

	mu         sync.Mutex
	captureErr string
	done       chan struct{}
	stopOnce   sync.Once
	wg         sync.WaitGroup
	fileMu     sync.Mutex
}

// testPorts reads LANSHARE_TEST_PORT: empty means the usual ports.
func testPorts(value string) ([]int, error) {
	if value == "" {
		return nil, nil
	}
	port, err := strconv.Atoi(value)
	if err != nil || port < 1 || port > 65535 {
		return nil, fmt.Errorf("LANSHARE_TEST_PORT %q is not a port", value)
	}
	return []int{port}, nil
}

// freePorts drops the ports another program holds on one of the addresses.
// Windows would let the server share such a port: it listens on every address,
// and the other program's more specific socket would get the connections.
func freePorts(ports []int, addresses []string) ([]int, error) {
	if ports == nil {
		for p := core.FirstPort; p <= core.LastPort; p++ {
			ports = append(ports, p)
		}
	}
	var free []int
	var lastErr error
next:
	for _, port := range ports {
		for _, address := range addresses {
			l, err := net.Listen("tcp4", net.JoinHostPort(address, strconv.Itoa(port)))
			if err != nil {
				lastErr = err
				continue next
			}
			l.Close()
		}
		free = append(free, port)
	}
	if len(free) == 0 {
		return nil, fmt.Errorf("no free port among %v: %w", ports, lastErr)
	}
	return free, nil
}

// noSource stands in when the screen cannot be captured: the page still works.
type noSource struct{}

func (noSource) Size() (int, int)                  { return 1920, 1080 }
func (noSource) SetDemand(bool, bool)              {}
func (noSource) RequestKeyFrame()                  {}
func (noSource) SetOutput(func(core.StreamOutput)) {}
func (noSource) Close()                            {}

func startApp(config appConfig) (*app, error) {
	if config.Log == nil {
		config.Log = func(string) {}
	}
	if config.Changed == nil {
		config.Changed = func() {}
	}
	a := &app{config: config, done: make(chan struct{})}
	source, err := config.Open(a.setCaptureError)
	if err != nil {
		a.setCaptureError(err)
		source = noSource{}
	}
	a.source = source
	a.passwords = core.NewPasswordManager(config.Clock)
	ports := config.Ports
	if config.Host == "" {
		probe := []string{"127.0.0.1"}
		for _, ip := range currentAddresses() {
			probe = append(probe, ip.String())
		}
		if ports, err = freePorts(ports, probe); err != nil {
			source.Close()
			return nil, err
		}
	}
	router := core.NewRouter(a.passwords, core.NewSessionStore(), core.NewRateLimiter(config.Clock), config.Web)
	a.server = core.NewServer(core.ServerConfig{Router: router, Source: source, Ports: ports,
		Host: config.Host, Log: config.Log})
	a.server.OnViewersChanged(func(int) { a.config.Changed() })
	a.passwords.AddObserver(func(core.Current) {
		a.writePassword()
		a.config.Changed()
	})
	if a.port, err = a.server.Start(); err != nil {
		source.Close()
		return nil, err
	}
	a.writePassword()
	a.wg.Add(1)
	go a.renewLoop()
	return a, nil
}

func (a *app) stop() {
	a.stopOnce.Do(func() {
		close(a.done)
		a.wg.Wait()
		a.server.Stop()
		a.source.Close()
	})
}

// renewLoop makes the next password on time even when nobody asks for it.
func (a *app) renewLoop() {
	defer a.wg.Done()
	for {
		wait := min(max(time.Until(a.passwords.Current().ExpiresAt), time.Second), renewCheck)
		select {
		case <-a.done:
			return
		case <-time.After(wait):
		}
	}
}

func (a *app) writePassword() {
	if a.config.PasswordFile == "" {
		return
	}
	a.fileMu.Lock()
	defer a.fileMu.Unlock()
	// Replace in one step, so a reader never sees half a password.
	temp := a.config.PasswordFile + ".tmp"
	err := os.WriteFile(temp, []byte(a.passwords.Current().Password), 0o600)
	if err == nil {
		err = os.Rename(temp, a.config.PasswordFile)
	}
	if err != nil {
		a.config.Log("password file: " + err.Error())
	}
}

// setCaptureError remembers why there is no picture; nil when there is again.
func (a *app) setCaptureError(err error) {
	message := ""
	if err != nil {
		message = err.Error()
	}
	a.mu.Lock()
	changed := message != a.captureErr
	a.captureErr = message
	a.mu.Unlock()
	if changed {
		if message != "" {
			a.config.Log("screen capture: " + message)
		} else {
			a.config.Log("screen capture works again")
		}
		if a.config.Changed != nil {
			a.config.Changed()
		}
	}
}

func (a *app) captureError() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.captureErr
}
