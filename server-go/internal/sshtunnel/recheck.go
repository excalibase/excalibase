package sshtunnel

import (
	"context"
	"errors"
	"fmt"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/service"
)

// ErrBadRecheck is a recheck naming a malformed id or too many.
var ErrBadRecheck = errors.New("ssh recheck: malformed or too many session ids")

// recheckCloseReason prefixes the refusal a recheck closed a session for.
const recheckCloseReason = "recheck:"

// Recheck re-decides each live session from live state and returns the ids
// the bastion must close: sessions refused now, sessions it has no open row
// for, and sessions whose allow names another user or project. It spends no
// open budget. A read that fails is an error, which the bastion counts as a
// missed recheck; a session whose facts cannot be read is neither closed nor
// marked, so only the bastion's missed-recheck rule or the sweeper ends it.
func (s *Service) Recheck(ctx context.Context, ids []string) ([]string, error) {
	if len(ids) > s.cfg.MaxRecheck {
		return nil, ErrBadRecheck
	}
	for _, id := range ids {
		if !ValidSessionID(id) {
			return nil, ErrBadRecheck
		}
	}
	sessions, err := s.store.Sessions(ctx, ids)
	if err != nil {
		return nil, fmt.Errorf("ssh recheck: read sessions: %w", err)
	}
	stillOpen, closes := s.decideAgain(ctx, sessions)
	closeIDs := missingFrom(ids, sessions)
	for _, c := range closes {
		closeIDs = append(closeIDs, c.SessionID)
	}
	if err := s.store.CloseSessions(ctx, closes); err != nil {
		return nil, fmt.Errorf("ssh recheck: close sessions: %w", err)
	}
	if err := s.store.MarkChecked(ctx, stillOpen); err != nil {
		return nil, fmt.Errorf("ssh recheck: mark sessions: %w", err)
	}
	return closeIDs, nil
}

// decideAgain asks the authorizer about each open session. Sessions with the
// same key, target and address share one answer within this call only.
func (s *Service) decideAgain(ctx context.Context, sessions []SessionState) ([]string, []Close) {
	var stillOpen []string
	var closes []Close
	answers := map[service.SSHAuthorizeRequest]domain.SSHDecision{}
	for _, session := range sessions {
		if session.Closed {
			closes = append(closes, Close{SessionID: session.ID, Reason: "closed"})
			continue
		}
		req := service.SSHAuthorizeRequest{KeyID: session.KeyID, Host: session.ProjectID, Port: session.Port, ClientIP: session.ClientIP}
		decision, seen := answers[req]
		if !seen {
			decision = s.authorizer.Authorize(ctx, req)
			answers[req] = decision
		}
		if !decision.Allow && decision.Reason == domain.SSHDenyUnavailable {
			continue
		}
		if reason := stillAllows(decision, session); reason != "" {
			closes = append(closes, Close{SessionID: session.ID, Reason: recheckCloseReason + string(reason)})
			continue
		}
		stillOpen = append(stillOpen, session.ID)
	}
	return stillOpen, closes
}

// stillAllows is "" when the decision allows this very session.
func stillAllows(decision domain.SSHDecision, session SessionState) domain.SSHDenyReason {
	switch {
	case !decision.Allow:
		return decision.Reason
	case decision.UserID != session.UserID || decision.ProjectID != session.ProjectID || decision.KeyID != session.KeyID:
		return domain.SSHDenyForbidden
	}
	return ""
}

// missingFrom is the asked ids with no row.
func missingFrom(ids []string, sessions []SessionState) []string {
	found := make(map[string]bool, len(sessions))
	for _, session := range sessions {
		found[session.ID] = true
	}
	var missing []string
	for _, id := range ids {
		if !found[id] {
			missing = append(missing, id)
			found[id] = true
		}
	}
	return missing
}
