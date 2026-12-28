// SPDX-License-Identifier: MIT

package core

import (
	"math"
	"slices"
	"strings"
	"sync"
	"time"
)

// Defaults of NewRateLimiter.
const (
	MaxFailures       = 5
	MaxGlobalFailures = 100
	Window            = 300 * time.Second
)

// RateLimiter counts wrong passwords per client. After MaxFailures within
// Window the client is locked for Window. IPv6 clients are counted per /64.
// Across all clients at most MaxGlobalFailures wrong passwords are accepted per
// Window; past that every login waits. Change the fields before first use only.
type RateLimiter struct {
	MaxFailures       int
	MaxGlobalFailures int
	Window            time.Duration

	clock       func() time.Time
	mu          sync.Mutex
	global      []time.Time
	failures    map[string][]time.Time
	lockedUntil map[string]time.Time
}

// NewRateLimiter uses the default limits. A nil clock means time.Now.
func NewRateLimiter(clock func() time.Time) *RateLimiter {
	return &RateLimiter{
		MaxFailures:       MaxFailures,
		MaxGlobalFailures: MaxGlobalFailures,
		Window:            Window,
		clock:             wallClock(clock),
		failures:          map[string][]time.Time{},
		lockedUntil:       map[string]time.Time{},
	}
}

// RetryAfter returns the seconds (rounded up, at least 1) the client must still
// wait, and whether it has to wait at all.
func (l *RateLimiter) RetryAfter(address string) (int, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.clock()
	ip := ClientKey(address)
	l.global = l.recent(l.global, now)
	if len(l.global) >= l.MaxGlobalFailures && len(l.global) > 0 {
		return seconds(l.global[0].Add(l.Window).Sub(now)), true
	}
	until, ok := l.lockedUntil[ip]
	if !ok {
		return 0, false
	}
	if !now.Before(until) {
		delete(l.lockedUntil, ip)
		delete(l.failures, ip)
		return 0, false
	}
	return seconds(until.Sub(now)), true
}

func seconds(d time.Duration) int {
	return max(1, int(math.Ceil(d.Seconds())))
}

func (l *RateLimiter) recent(times []time.Time, now time.Time) []time.Time {
	return slices.DeleteFunc(times, func(t time.Time) bool { return now.Sub(t) >= l.Window })
}

// RecordFailure records a wrong password and reports whether it locked the client.
func (l *RateLimiter) RecordFailure(address string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.clock()
	ip := ClientKey(address)
	l.prune(now)
	l.global = append(l.recent(l.global, now), now)
	list := append(l.recent(l.failures[ip], now), now)
	if len(list) >= l.MaxFailures {
		l.lockedUntil[ip] = now.Add(l.Window)
		delete(l.failures, ip)
		return true
	}
	l.failures[ip] = list
	return false
}

// RecordSuccess forgets earlier failures, but an active lock stays.
func (l *RateLimiter) RecordSuccess(address string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.failures, ClientKey(address))
}

// prune must be called with mu held. It bounds memory when many addresses try.
func (l *RateLimiter) prune(now time.Time) {
	if len(l.failures)+len(l.lockedUntil) <= 1024 {
		return
	}
	for ip, times := range l.failures {
		if !slices.ContainsFunc(times, func(t time.Time) bool { return now.Sub(t) < l.Window }) {
			delete(l.failures, ip)
		}
	}
	for ip, until := range l.lockedUntil {
		if !until.After(now) {
			delete(l.lockedUntil, ip)
		}
	}
}

// ClientKey is the key an address is counted under: IPv4 (also IPv4-mapped
// IPv6) as is, IPv6 by its first 64 bits. Zone ids ("%en0") are ignored.
func ClientKey(address string) string {
	a := strings.ToLower(address)
	a, _, _ = strings.Cut(a, "%")
	if strings.HasPrefix(a, "[") && strings.HasSuffix(a, "]") {
		a = a[1 : len(a)-1]
	}
	if !strings.Contains(a, ":") {
		return a
	}
	if last := a[strings.LastIndex(a, ":")+1:]; strings.Contains(last, ".") {
		return last // ::ffff:192.168.1.5
	}
	halves := strings.Split(a, "::")
	if len(halves) > 2 {
		return a
	}
	groupsOf := func(s string) []string {
		if s == "" {
			return nil
		}
		return strings.Split(s, ":")
	}
	head := groupsOf(halves[0])
	var tail []string
	if len(halves) == 2 {
		tail = groupsOf(halves[1])
	}
	missing := 8 - len(head) - len(tail)
	if missing < 0 || (len(halves) != 2 && missing != 0) {
		return a
	}
	groups := append([]string{}, head...)
	for range missing {
		groups = append(groups, "0")
	}
	groups = append(groups, tail...)
	prefix := make([]string, 4)
	for i := range prefix {
		if prefix[i] = strings.TrimLeft(groups[i], "0"); prefix[i] == "" {
			prefix[i] = "0"
		}
	}
	return strings.Join(prefix, ":") + "::/64"
}
