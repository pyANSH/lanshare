// SPDX-License-Identifier: MIT

package main

import (
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"lanshare"
	"lanshare/internal/core"
)

func testConfig() appConfig {
	return appConfig{Ports: []int{0}, Host: "127.0.0.1", Web: lanshare.WebFS(),
		Open: func(func(error)) (core.VideoSource, error) { return noSource{}, nil }}
}

func get(t *testing.T, port int, path string) string {
	t.Helper()
	client := http.Client{Timeout: 5 * time.Second}
	r, err := client.Get("http://127.0.0.1:" + strconv.Itoa(port) + path)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Body.Close()
	body, _ := io.ReadAll(r.Body)
	if r.StatusCode != 200 {
		t.Fatalf("%s: %d %s", path, r.StatusCode, body)
	}
	return string(body)
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(5 * time.Second); !ok(); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("timed out: " + what)
		}
	}
}

func TestAppServesAndWritesThePassword(t *testing.T) {
	config := testConfig()
	config.PasswordFile = filepath.Join(t.TempDir(), "password")
	var changes atomic.Int32
	config.Changed = func() { changes.Add(1) }
	a, err := startApp(config)
	if err != nil {
		t.Fatal(err)
	}
	defer a.stop()
	if got := get(t, a.port, "/api/status"); !strings.Contains(got, `"authenticated":false`) {
		t.Fatal(got)
	}
	if !strings.Contains(get(t, a.port, "/"), "LANShare") {
		t.Fatal("no page")
	}
	read := func() string { b, _ := os.ReadFile(config.PasswordFile); return string(b) }
	first := read()
	if first == "" || first != a.passwords.Current().Password {
		t.Fatalf("file %q", first)
	}
	a.passwords.Renew()
	if second := read(); second == first || second != a.passwords.Current().Password {
		t.Fatalf("file after renew %q", second)
	}
	if changes.Load() == 0 {
		t.Fatal("renew not reported")
	}
}

func TestAppRenewsAnExpiredPasswordByItself(t *testing.T) {
	var offset atomic.Int64
	config := testConfig()
	// Just short of expiry: the loop must notice within a second or two.
	config.Clock = func() time.Time { return time.Now().Round(0).Add(time.Duration(offset.Load())) }
	config.PasswordFile = filepath.Join(t.TempDir(), "password")
	a, err := startApp(config)
	if err != nil {
		t.Fatal(err)
	}
	defer a.stop()
	first, _ := os.ReadFile(config.PasswordFile)
	offset.Store(int64(25 * time.Hour))
	deadline := time.Now().Add(renewCheck + 5*time.Second)
	for {
		now, _ := os.ReadFile(config.PasswordFile)
		if string(now) != string(first) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("not renewed")
		}
		time.Sleep(200 * time.Millisecond)
	}
}

func TestAppServesWithoutCapture(t *testing.T) {
	config := testConfig()
	config.Open = func(func(error)) (core.VideoSource, error) { return nil, errors.New("no monitor") }
	a, err := startApp(config)
	if err != nil {
		t.Fatal(err)
	}
	defer a.stop()
	get(t, a.port, "/api/status")
	if a.captureError() != "no monitor" {
		t.Fatalf("error %q", a.captureError())
	}
}

func TestAppFollowsCaptureErrors(t *testing.T) {
	config := testConfig()
	var report func(error)
	config.Open = func(f func(error)) (core.VideoSource, error) { report = f; return noSource{}, nil }
	var changes atomic.Int32
	config.Changed = func() { changes.Add(1) }
	a, err := startApp(config)
	if err != nil {
		t.Fatal(err)
	}
	defer a.stop()
	report(errors.New("lost"))
	report(errors.New("lost"))
	if a.captureError() != "lost" || changes.Load() != 1 {
		t.Fatalf("%q, %d changes", a.captureError(), changes.Load())
	}
	report(nil)
	eventually(t, "recovered", func() bool { return a.captureError() == "" && changes.Load() == 2 })
}

func TestAppFailsWhenThePortIsTaken(t *testing.T) {
	taken, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer taken.Close()
	config := testConfig()
	config.Ports = []int{taken.Addr().(*net.TCPAddr).Port}
	if a, err := startApp(config); err == nil {
		a.stop()
		t.Fatal("started on a taken port")
	}
}

// Windows lets sockets share a port in more ways than Linux does: a port held
// by another program on any address must be passed over.
func TestAppSkipsAPortAnotherProgramHolds(t *testing.T) {
	for _, held := range []string{"0.0.0.0:0", "127.0.0.1:0", "[::]:0"} {
		other, err := net.Listen("tcp", held)
		if err != nil {
			t.Log(held, err)
			continue
		}
		port := other.Addr().(*net.TCPAddr).Port
		config := testConfig()
		config.Host = ""
		config.Ports = []int{port, 0}
		a, err := startApp(config)
		if err != nil {
			t.Fatal(err)
		}
		if a.port == port {
			t.Errorf("shared port %d held on %s", port, held)
		}
		a.stop()
		a.stop() // twice is fine
		other.Close()
	}
}

func TestTestPorts(t *testing.T) {
	if p, err := testPorts(""); err != nil || p != nil {
		t.Fatal(p, err)
	}
	if p, err := testPorts("8095"); err != nil || len(p) != 1 || p[0] != 8095 {
		t.Fatal(p, err)
	}
	for _, bad := range []string{"x", "0", "70000", "-1"} {
		if _, err := testPorts(bad); err == nil {
			t.Error(bad, "accepted")
		}
	}
}
