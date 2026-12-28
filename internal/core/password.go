// SPDX-License-Identifier: MIT

// Package core is the platform-neutral part of LANShare: password, sessions,
// rate limit, HTTP parser and router, WebSocket, frame format and the server.
// It is a port of Sources/LANShareCore, which is the reference behaviour.
package core

import (
	"crypto/rand"
	"crypto/subtle"
	"fmt"
	"math/big"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
)

// DefaultValidity is how long a password lasts.
const DefaultValidity = 24 * time.Hour

// passwordDigits leaves out 0 and 1, so nothing can be mistaken for l or O.
const passwordDigits = "23456789"

// Current is the password in force.
type Current struct {
	Password  string
	CreatedAt time.Time
	ExpiresAt time.Time
	// Generation increases by one with each new password. Sessions remember the
	// generation they were created in and are only valid while it is current.
	Generation int
}

// PasswordManager holds the one shared password for the viewer page.
type PasswordManager struct {
	clock    func() time.Time
	validity time.Duration
	generate func() string

	mu        sync.Mutex
	state     Current
	observers map[int]func(Current)
	nextID    int
}

// PasswordOption changes a PasswordManager at creation.
type PasswordOption func(*PasswordManager)

// WithGenerator replaces the random password generator.
func WithGenerator(generate func() string) PasswordOption {
	return func(m *PasswordManager) { m.generate = generate }
}

// WithValidity replaces the 24 hour validity.
func WithValidity(validity time.Duration) PasswordOption {
	return func(m *PasswordManager) { m.validity = validity }
}

// NewPasswordManager makes the first password. A nil clock means time.Now.
func NewPasswordManager(clock func() time.Time, options ...PasswordOption) *PasswordManager {
	m := &PasswordManager{
		clock:     wallClock(clock),
		validity:  DefaultValidity,
		generate:  RandomPassword,
		observers: map[int]func(Current){},
	}
	for _, option := range options {
		option(m)
	}
	now := m.clock()
	m.state = Current{Password: m.generate(), CreatedAt: now, ExpiresAt: now.Add(m.validity), Generation: 1}
	return m
}

// wallClock drops the monotonic reading: expiry and lock times must keep
// counting while the computer sleeps.
func wallClock(clock func() time.Time) func() time.Time {
	if clock == nil {
		clock = time.Now
	}
	return func() time.Time { return clock().Round(0) }
}

// Current returns the valid password, renewing it first if it has expired.
func (m *PasswordManager) Current() Current {
	m.mu.Lock()
	now := m.clock()
	if !now.Before(m.state.ExpiresAt) {
		renewed := m.makeNext(now)
		m.mu.Unlock()
		m.notify(renewed)
		return renewed
	}
	value := m.state
	m.mu.Unlock()
	return value
}

// Renew makes a new password right away. All sessions from the old one end.
func (m *PasswordManager) Renew() Current {
	m.mu.Lock()
	renewed := m.makeNext(m.clock())
	m.mu.Unlock()
	m.notify(renewed)
	return renewed
}

// Verify reports whether input matches the current password. Case, spaces and
// dashes are ignored.
func (m *PasswordManager) Verify(input string) bool {
	expected := Normalize(m.Current().Password)
	given := Normalize(input)
	return given != "" && subtle.ConstantTimeCompare([]byte(given), []byte(expected)) == 1
}

// AddObserver calls observer after every renewal, on the goroutine that caused it.
func (m *PasswordManager) AddObserver(observer func(Current)) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.nextID++
	m.observers[m.nextID] = observer
	return m.nextID
}

// RemoveObserver removes what AddObserver added.
func (m *PasswordManager) RemoveObserver(id int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.observers, id)
}

// makeNext must be called with mu held.
func (m *PasswordManager) makeNext(now time.Time) Current {
	password := m.generate()
	// Never hand out the same password twice in a row.
	for attempts := 0; password == m.state.Password && attempts < 8; attempts++ {
		password = m.generate()
	}
	m.state = Current{Password: password, CreatedAt: now, ExpiresAt: now.Add(m.validity), Generation: m.state.Generation + 1}
	return m.state
}

func (m *PasswordManager) notify(value Current) {
	m.mu.Lock()
	ids := make([]int, 0, len(m.observers))
	for id := range m.observers {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	list := make([]func(Current), len(ids))
	for i, id := range ids {
		list[i] = m.observers[id]
	}
	m.mu.Unlock()
	for _, observer := range list {
		observer(value)
	}
}

// Normalize lowercases and drops white space, dashes and underscores.
func Normalize(s string) string {
	return strings.Map(func(r rune) rune {
		if r == '-' || r == '_' || unicode.IsSpace(r) {
			return -1
		}
		return r
	}, strings.ToLower(s))
}

// RandomPassword returns something like "maple-river-42".
func RandomPassword() string {
	first := randomIndex(len(wordList))
	second := randomIndex(len(wordList))
	for second == first {
		second = randomIndex(len(wordList))
	}
	return fmt.Sprintf("%s-%s-%c%c", wordList[first], wordList[second],
		passwordDigits[randomIndex(len(passwordDigits))], passwordDigits[randomIndex(len(passwordDigits))])
}

func randomIndex(n int) int {
	v, err := rand.Int(rand.Reader, big.NewInt(int64(n)))
	if err != nil {
		panic(err) // crypto/rand does not fail on supported systems
	}
	return int(v.Int64())
}
