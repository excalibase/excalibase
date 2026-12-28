package revokedkeys

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// The second part of the list: the app sign-ins that are over (EXC-1325). An
// ended sign-in never comes back, so a held one is only dropped when it expires.

var _ = promauto.NewGaugeFunc(prometheus.GaugeOpts{
	Name: "excalibase_ended_sessions_listed",
	Help: "Ended app sign-ins this copy holds.",
}, func() float64 {
	list := running.Load()
	if list == nil {
		return 0
	}
	list.mu.RLock()
	defer list.mu.RUnlock()
	return float64(len(list.sessions))
})

type session struct{ project, id string }

// EndSessions lists the sign-ins of a project as over until expiresAt. It is
// all or nothing, and this copy refuses them as soon as it returns.
func (l *List) EndSessions(ctx context.Context, projectID string, sessionIDs []string, expiresAt time.Time) error {
	if len(sessionIDs) == 0 {
		return nil
	}
	// The caller going away must not stop the write halfway.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), l.timeLimit)
	defer cancel()
	if err := l.store.RecordEndedSessions(ctx, projectID, sessionIDs, expiresAt, l.now()); err != nil {
		return fmt.Errorf("write the ended sessions: %w", err)
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, id := range sessionIDs {
		l.sessions[session{projectID, id}] = expiresAt
	}
	return nil
}

// SessionEnded reports whether this sign-in of the project is over.
func (l *List) SessionEnded(projectID, sessionID string) bool {
	l.mu.RLock()
	defer l.mu.RUnlock()
	_, ended := l.sessions[session{projectID, sessionID}]
	return ended
}

// ReadSessions takes the ids of every ended sign-in from the store, sorted and once each.
func (l *List) ReadSessions(ctx context.Context) ([]string, error) {
	rows, err := l.store.EndedSessions(ctx, l.now())
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(rows))
	for _, row := range rows {
		ids = append(ids, row.SessionID)
	}
	slices.Sort(ids)
	return slices.Compact(ids), nil
}

// refreshSessions adds what other copies wrote and drops what expired; a failed
// read keeps what is held.
func (l *List) refreshSessions(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, l.timeLimit)
	defer cancel()
	read, err := l.store.EndedSessions(ctx, l.now())
	if err != nil {
		return fmt.Errorf("read the ended sessions: %w", err)
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.sessions = heldSessions(l.sessions, read, l.now())
	return nil
}

// heldSessions is a new set: the unexpired ones of held, and every read row. A
// read that began before a write of this copy does not take that write off.
func heldSessions(held map[session]time.Time, read []domain.EndedSession, now time.Time) map[session]time.Time {
	next := make(map[session]time.Time, len(read))
	for listed, expiresAt := range held {
		if expiresAt.After(now) {
			next[listed] = expiresAt
		}
	}
	for _, row := range read {
		next[session{row.ProjectID, row.SessionID}] = row.ExpiresAt
	}
	return next
}
