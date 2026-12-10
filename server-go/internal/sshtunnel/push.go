package sshtunnel

import (
	"context"
	"errors"
	"fmt"
)

// ErrEmptyScope is a push that names nothing to look at.
var ErrEmptyScope = errors.New("ssh push: the scope names nothing")

// Push decides again, from live state, each open tunnel the scope can reach
// and closes the ones no longer allowed. It is the push half of the recheck:
// the same decision, run when something changed instead of every 30 s. It
// returns the closed session ids; a session whose facts cannot be read is kept
// for the periodic recheck to settle.
func (s *Service) Push(ctx context.Context, scope Scope) ([]string, error) {
	if scope.empty() {
		return nil, ErrEmptyScope
	}
	sessions, err := s.store.OpenSessionsIn(ctx, scope)
	if err != nil {
		return nil, fmt.Errorf("ssh push: read sessions: %w", err)
	}
	stillOpen, closes := s.decideAgain(ctx, sessions)
	if err := s.store.CloseSessions(ctx, closes); err != nil {
		return nil, fmt.Errorf("ssh push: close sessions: %w", err)
	}
	if err := s.store.MarkChecked(ctx, stillOpen); err != nil {
		return nil, fmt.Errorf("ssh push: mark sessions: %w", err)
	}
	closeIDs := make([]string, len(closes))
	for i, c := range closes {
		closeIDs[i] = c.SessionID
	}
	return closeIDs, nil
}
