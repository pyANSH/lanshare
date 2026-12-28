// SPDX-License-Identifier: MIT

package core

import (
	"encoding/json"
	"strconv"
	"sync"
	"testing"
	"time"
)

// testClock is moved by hand.
type testClock struct {
	mu  sync.Mutex
	now time.Time
}

func newClock() *testClock { return &testClock{now: time.Unix(1_800_000_000, 0)} }

func (c *testClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *testClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

func fixed(password string) PasswordOption { return WithGenerator(func() string { return password }) }

func request(method, path, body string, headers ...[2]string) Request {
	if body != "" {
		headers = append(headers, [2]string{"Content-Length", strconv.Itoa(len(body))})
	}
	return Request{Method: method, Path: path, Version: "HTTP/1.1", Headers: headers, Body: []byte(body)}
}

func decodeJSON(t *testing.T, data []byte) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatalf("bad JSON %q: %v", data, err)
	}
	return m
}

func equal[T comparable](t *testing.T, got, want T, what ...any) {
	t.Helper()
	if got != want {
		t.Errorf("got %v, want %v %v", got, want, what)
	}
}
