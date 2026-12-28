// SPDX-License-Identifier: MIT

package core

import (
	"crypto/rand"
	"encoding/hex"
	"sync"
)

// SessionStore keeps logged-in browser sessions. A token is 32 random bytes as
// 64 hex characters and belongs to one password generation.
type SessionStore struct {
	mu          sync.Mutex
	sessions    map[string]int
	maxSessions int
}

// NewSessionStore keeps at most 1000 sessions, or the given number.
func NewSessionStore(maxSessions ...int) *SessionStore {
	max := 1000
	if len(maxSessions) > 0 {
		max = maxSessions[0]
	}
	return &SessionStore{sessions: map[string]int{}, maxSessions: max}
}

// Create makes a session for generation and returns its token.
func (s *SessionStore) Create(generation int) string {
	var raw [32]byte
	rand.Read(raw[:]) // never fails (Go 1.24+)
	token := hex.EncodeToString(raw[:])
	s.mu.Lock()
	defer s.mu.Unlock()
	// Old generations are useless; drop them before adding.
	for t, g := range s.sessions {
		if g != generation {
			delete(s.sessions, t)
		}
	}
	if len(s.sessions) >= s.maxSessions {
		for victim := range s.sessions {
			delete(s.sessions, victim)
			break
		}
	}
	s.sessions[token] = generation
	return token
}

// IsValid reports whether token is a session of generation.
func (s *SessionStore) IsValid(token string, generation int) bool {
	if len(token) != 64 {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	g, ok := s.sessions[token]
	return ok && g == generation
}

// Remove ends one session.
func (s *SessionStore) Remove(token string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.sessions, token)
}

// RemoveAll ends every session.
func (s *SessionStore) RemoveAll() {
	s.mu.Lock()
	defer s.mu.Unlock()
	clear(s.sessions)
}

// Count is the number of stored sessions.
func (s *SessionStore) Count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.sessions)
}
