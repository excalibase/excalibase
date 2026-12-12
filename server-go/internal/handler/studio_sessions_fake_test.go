package handler

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"sync/atomic"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// mockSessionSeq numbers the fake's session ids, so an id is never reused after a revoke.
var mockSessionSeq atomic.Int64

// mockSession is the listing row CreateSessionToken writes beside a session token.
type mockSession struct {
	id     string
	origin domain.StudioSessionOrigin
}

func (s *mockTokenStore) CreateSessionToken(_ context.Context, t *domain.AccessToken, origin domain.StudioSessionOrigin) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	// Like the table's check: a row without a method is refused, and the token with it.
	if s.failSave || origin.Method == "" {
		return errors.New("db error")
	}
	if s.sessions == nil {
		s.sessions = map[string]mockSession{}
	}
	s.tokens[t.TokenHash] = t
	s.sessions[t.TokenHash] = mockSession{id: fmt.Sprintf("00000000-0000-4000-8000-%012d", mockSessionSeq.Add(1)), origin: origin}
	return nil
}

func (s *mockTokenStore) ListStudioSessions(_ context.Context, userID string, now time.Time) ([]domain.StudioSession, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failList {
		return nil, errors.New("db error")
	}
	out := []domain.StudioSession{}
	for hash, row := range s.sessions {
		tok := s.tokens[hash]
		if tok == nil || tok.UserID != userID || tok.Scopes != "session" || (tok.ExpiresAt != nil && !tok.ExpiresAt.After(now)) {
			continue
		}
		out = append(out, domain.StudioSession{ID: row.id, TokenHash: hash, Method: row.origin.Method, Network: row.origin.Network,
			Agent: row.origin.Agent, CreatedAt: *tok.CreatedAt, LastUsed: tok.LastUsed, ExpiresAt: tok.ExpiresAt})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

func (s *mockTokenStore) RevokeStudioSession(_ context.Context, userID, sessionID, keepHash string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failDelete {
		return false, errors.New("db error")
	}
	for hash, row := range s.sessions {
		tok := s.tokens[hash]
		if row.id == sessionID && tok != nil && tok.UserID == userID && tok.Scopes == "session" && hash != keepHash {
			delete(s.tokens, hash)
			delete(s.sessions, hash)
			return true, nil
		}
	}
	return false, nil
}

func (s *mockTokenStore) RevokeOtherStudioSessions(_ context.Context, userID, keepHash string) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failDelete {
		return 0, errors.New("db error")
	}
	var ended int64
	for hash, tok := range s.tokens {
		if tok.UserID == userID && tok.Scopes == "session" && hash != keepHash {
			delete(s.tokens, hash)
			delete(s.sessions, hash)
			ended++
		}
	}
	return ended, nil
}
