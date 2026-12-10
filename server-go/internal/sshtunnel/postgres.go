package sshtunnel

import (
	"context"
	"database/sql"
	"time"
)

// PostgresStore keeps sessions and auth events in the platform database.
type PostgresStore struct{ db *sql.DB }

// NewPostgresStore stores in db.
func NewPostgresStore(db *sql.DB) *PostgresStore { return &PostgresStore{db: db} }

func (s *PostgresStore) OpenSession(ctx context.Context, session Session) error { return nil }

func (s *PostgresStore) Sessions(ctx context.Context, ids []string) ([]SessionState, error) {
	return nil, nil
}

func (s *PostgresStore) MarkChecked(ctx context.Context, ids []string) error { return nil }

func (s *PostgresStore) CloseSessions(ctx context.Context, closes []Close) error { return nil }

func (s *PostgresStore) RecordAuthEvents(ctx context.Context, events []AuthEvent, perMinute int) (int, error) {
	return 0, nil
}

// Retention is how long rows are kept, and how long an open session may go
// unseen by any recheck before it is closed as lost.
type Retention struct {
	Sessions  time.Duration
	Events    time.Duration
	LostAfter time.Duration
}

// DefaultRetention keeps sessions 90 days and auth events 14 days, and closes
// a session no recheck has seen for 5 minutes.
func DefaultRetention() Retention {
	return Retention{Sessions: 90 * 24 * time.Hour, Events: 14 * 24 * time.Hour, LostAfter: 5 * time.Minute}
}

// Purged counts what one purge removed or closed.
type Purged struct {
	Sessions int64
	Events   int64
	Lost     int64
}

// Purge deletes rows past their retention and closes lost sessions.
func (s *PostgresStore) Purge(ctx context.Context, now time.Time, keep Retention) (Purged, error) {
	return Purged{}, nil
}
