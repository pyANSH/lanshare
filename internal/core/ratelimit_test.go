// SPDX-License-Identifier: MIT

package core

import (
	"strconv"
	"testing"
	"time"
)

func limitedRouter() (*testClock, func(password, ip string) Response) {
	clock := newClock()
	router := NewRouter(NewPasswordManager(clock.Now, fixed("maple-river-42")), NewSessionStore(), NewRateLimiter(clock.Now), nil)
	return clock, func(password, ip string) Response {
		req := request("POST", "/api/login", `{"password":"`+password+`"}`, [2]string{"Content-Type", "application/json"})
		return router.Route(req, ip).HTTPResponse()
	}
}

func TestFiveWrongPasswordsLockTheIP(t *testing.T) {
	clock, login := limitedRouter()
	for i := range 5 {
		equal(t, login("wrong-"+strconv.Itoa(i), "10.0.0.5").Status, 401)
		clock.advance(10 * time.Second)
	}
	blocked := login("wrong", "10.0.0.5")
	equal(t, blocked.Status, 429)
	// Locked at the fifth failure, 10 s ago.
	retry, _ := blocked.Header("Retry-After")
	equal(t, retry, "290")
	equal(t, string(blocked.Body), `{"error":"rate_limited","retryAfter":290}`)
}

func TestCorrectPasswordIsAlsoRefusedWhileLocked(t *testing.T) {
	_, login := limitedRouter()
	for range 5 {
		login("nope", "10.0.0.5")
	}
	r := login("maple-river-42", "10.0.0.5")
	equal(t, r.Status, 429)
	_, cookie := r.Header("Set-Cookie")
	equal(t, cookie, false)
}

func TestOtherIPsAreUnaffected(t *testing.T) {
	_, login := limitedRouter()
	for range 5 {
		login("nope", "10.0.0.5")
	}
	equal(t, login("nope", "10.0.0.6").Status, 401)
	equal(t, login("maple-river-42", "10.0.0.7").Status, 204)
}

func TestLockEndsWhenTheWindowPasses(t *testing.T) {
	clock, login := limitedRouter()
	for range 5 {
		login("nope", "10.0.0.5")
	}
	clock.advance(299 * time.Second)
	r := login("maple-river-42", "10.0.0.5")
	equal(t, r.Status, 429)
	retry, _ := r.Header("Retry-After")
	equal(t, retry, "1")
	clock.advance(time.Second)
	equal(t, login("maple-river-42", "10.0.0.5").Status, 204)
}

func TestFailuresOutsideTheWindowDoNotCount(t *testing.T) {
	clock, login := limitedRouter()
	for range 4 {
		login("nope", "10.0.0.5")
	}
	clock.advance(301 * time.Second)
	equal(t, login("nope", "10.0.0.5").Status, 401)
	equal(t, login("nope", "10.0.0.5").Status, 401)
	equal(t, login("maple-river-42", "10.0.0.5").Status, 204)
}

func wait(l *RateLimiter, ip string) int {
	n, _ := l.RetryAfter(ip)
	return n
}

func TestRetryAfterCountsDown(t *testing.T) {
	clock := newClock()
	limiter := NewRateLimiter(clock.Now)
	equal(t, wait(limiter, "a"), 0)
	for i := range 5 {
		equal(t, limiter.RecordFailure("a"), i == 4)
	}
	equal(t, wait(limiter, "a"), 300)
	clock.advance(100500 * time.Millisecond)
	equal(t, wait(limiter, "a"), 200)
	limiter.RecordSuccess("a")
	equal(t, wait(limiter, "a"), 200, "success must not lift an active lock")
	clock.advance(200 * time.Second)
	_, limited := limiter.RetryAfter("a")
	equal(t, limited, false)
}

func TestIPv6CountedPerSlash64(t *testing.T) {
	equal(t, ClientKey("fe80::1%en0"), "fe80:0:0:0::/64")
	equal(t, ClientKey("2001:db8:1:2::a"), ClientKey("2001:0db8:0001:0002:ffff::b"))
	equal(t, ClientKey("2001:db8:1:2::a") == ClientKey("2001:db8:1:3::a"), false)
	equal(t, ClientKey("::ffff:192.168.1.5"), "192.168.1.5")
	equal(t, ClientKey("10.0.0.5"), "10.0.0.5")
	limiter := NewRateLimiter(newClock().Now)
	for i := range 5 {
		limiter.RecordFailure("2001:db8:1:2::" + strconv.Itoa(i+1))
	}
	equal(t, wait(limiter, "2001:db8:1:2::99"), 300, "other address in same /64 is locked")
	equal(t, wait(limiter, "2001:db8:1:3::1"), 0)
}

func TestGlobalBudgetSlowsEveryone(t *testing.T) {
	clock := newClock()
	limiter := NewRateLimiter(clock.Now)
	limiter.MaxGlobalFailures = 10
	for i := range 10 {
		limiter.RecordFailure("10.0.1." + strconv.Itoa(i))
	}
	equal(t, wait(limiter, "10.0.9.9"), 300, "fresh address must wait too")
	clock.advance(300 * time.Second)
	equal(t, wait(limiter, "10.0.9.9"), 0)
}

func TestDefaultGlobalBudgetIs100(t *testing.T) {
	limiter := NewRateLimiter(newClock().Now)
	for i := range 99 {
		limiter.RecordFailure("10.0.1." + strconv.Itoa(i))
	}
	equal(t, wait(limiter, "10.0.9.9"), 0)
	limiter.RecordFailure("10.0.2.1")
	equal(t, wait(limiter, "10.0.9.9"), 300)
}
