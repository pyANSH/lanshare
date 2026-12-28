// SPDX-License-Identifier: MIT

package core

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestPasswordFormatIsEasyToType(t *testing.T) {
	seen := map[string]bool{}
	format := regexp.MustCompile(`^([a-z]+)-([a-z]+)-[2-9]{2}$`)
	for range 500 {
		p := RandomPassword()
		parts := format.FindStringSubmatch(p)
		if parts == nil || !slices.Contains(wordList, parts[1]) || !slices.Contains(wordList, parts[2]) || parts[1] == parts[2] {
			t.Fatalf("bad password %q", p)
		}
		seen[p] = true
	}
	if len(seen) <= 450 {
		t.Errorf("passwords should be random, got %d distinct", len(seen))
	}
}

func TestWordListIsCleanAndLargeEnough(t *testing.T) {
	equal(t, len(wordList), 256)
	sorted := slices.Sorted(slices.Values(wordList))
	equal(t, len(slices.Compact(sorted)), 256)
	for _, w := range wordList {
		if len(w) > 8 || strings.Trim(w, "abcdefghijklmnopqrstuvwxyz") != "" {
			t.Errorf("bad word %q", w)
		}
	}
}

func TestExpiresExactly24HoursAfterCreation(t *testing.T) {
	clock := newClock()
	c := NewPasswordManager(clock.Now).Current()
	equal(t, c.CreatedAt, clock.Now())
	equal(t, c.ExpiresAt.Sub(c.CreatedAt), 24*time.Hour)
	equal(t, c.Generation, 1)
}

func TestStaysTheSameBeforeExpiry(t *testing.T) {
	clock := newClock()
	pm := NewPasswordManager(clock.Now)
	first := pm.Current()
	clock.advance(24*time.Hour - time.Second)
	equal(t, pm.Current(), first)
	equal(t, pm.Verify(first.Password), true)
}

func TestAutoRenewsAfterExpiryAndNotifies(t *testing.T) {
	clock := newClock()
	counter := 0
	pm := NewPasswordManager(clock.Now, WithGenerator(func() string { counter++; return "word-test-" + strconv.Itoa(counter) }))
	first := pm.Current()
	var notified []Current
	pm.AddObserver(func(c Current) { notified = append(notified, c) })
	clock.advance(24 * time.Hour)
	// The old password no longer works, even before anyone read Current.
	equal(t, pm.Verify(first.Password), false)
	second := pm.Current()
	if second.Password == first.Password {
		t.Error("password unchanged")
	}
	equal(t, second.Generation, 2)
	equal(t, second.CreatedAt, clock.Now())
	equal(t, second.ExpiresAt, clock.Now().Add(24*time.Hour))
	if !slices.Equal(notified, []Current{second}) {
		t.Errorf("notified %v", notified)
	}
	equal(t, pm.Verify(second.Password), true)
}

func TestManualRenewChangesPasswordAndNotifies(t *testing.T) {
	clock := newClock()
	pm := NewPasswordManager(clock.Now)
	first := pm.Current()
	count := 0
	pm.AddObserver(func(Current) { count++ })
	clock.advance(time.Minute)
	second := pm.Renew()
	if first.Password == second.Password {
		t.Error("password unchanged")
	}
	equal(t, second.Generation, first.Generation+1)
	equal(t, second.ExpiresAt, clock.Now().Add(24*time.Hour))
	equal(t, count, 1)
	equal(t, pm.Verify(first.Password), false)
}

func TestRenewNeverRepeatsPassword(t *testing.T) {
	calls := 0
	pm := NewPasswordManager(nil, WithGenerator(func() string {
		calls++
		if calls < 4 {
			return "same-same-22"
		}
		return "other-word-33"
	}))
	equal(t, pm.Current().Password, "same-same-22")
	equal(t, pm.Renew().Password, "other-word-33")
}

func TestVerifyIgnoresCaseSpacesAndDashes(t *testing.T) {
	pm := NewPasswordManager(nil, fixed("maple-river-42"))
	for _, ok := range []string{"maple-river-42", "Maple River 42", " mapleriver42 ", "MAPLE-RIVER-42"} {
		equal(t, pm.Verify(ok), true, ok)
	}
	for _, bad := range []string{"maple-river-43", "maple-river", "", "   "} {
		equal(t, pm.Verify(bad), false, bad)
	}
}

func TestRemovedObserverIsNotCalled(t *testing.T) {
	pm := NewPasswordManager(nil)
	count := 0
	pm.RemoveObserver(pm.AddObserver(func(Current) { count++ }))
	pm.Renew()
	equal(t, count, 0)
}

func TestRenewInvalidatesAllSessions(t *testing.T) {
	clock := newClock()
	pm := NewPasswordManager(clock.Now)
	store := NewSessionStore()
	router := NewRouter(pm, store, NewRateLimiter(clock.Now), nil)
	a := store.Create(pm.Current().Generation)
	b := store.Create(pm.Current().Generation)
	equal(t, router.IsSessionValid(a), true)
	equal(t, router.IsSessionValid(b), true)
	pm.Renew()
	equal(t, router.IsSessionValid(a), false)
	equal(t, router.IsSessionValid(b), false)
	equal(t, store.Count(), 0)
}

func TestExpiryInvalidatesAllSessions(t *testing.T) {
	clock := newClock()
	pm := NewPasswordManager(clock.Now)
	store := NewSessionStore()
	router := NewRouter(pm, store, NewRateLimiter(clock.Now), nil)
	token := store.Create(pm.Current().Generation)
	clock.advance(24*time.Hour - 10*time.Second)
	equal(t, router.IsSessionValid(token), true)
	clock.advance(10 * time.Second)
	equal(t, router.IsSessionValid(token), false)
}

func TestTokensAre32ByteHexAndUnique(t *testing.T) {
	store := NewSessionStore()
	seen := map[string]bool{}
	for range 200 {
		token := store.Create(1)
		if len(token) != 64 || strings.Trim(token, "0123456789abcdef") != "" {
			t.Fatalf("bad token %q", token)
		}
		seen[token] = true
	}
	equal(t, len(seen), 200)
}

func TestValidityIsTiedToGeneration(t *testing.T) {
	store := NewSessionStore()
	token := store.Create(3)
	equal(t, store.IsValid(token, 3), true)
	equal(t, store.IsValid(token, 4), false)
	equal(t, store.IsValid("", 3), false)
	equal(t, store.IsValid("abc", 3), false)
	store.Remove(token)
	equal(t, store.IsValid(token, 3), false)
}

func TestSessionCountIsBounded(t *testing.T) {
	store := NewSessionStore(3)
	for range 10 {
		store.Create(1)
	}
	equal(t, store.Count(), 3)
}
