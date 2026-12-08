package edgefn

import (
	"context"
	"database/sql"
	"fmt"
	"sync/atomic"
	"time"
)

// TurnStore is the lease on one function's turn that every replica sees (EXC-31). A lease is a row, so it holds no
// connection while it is held, and it ends by itself at expiresAt (the database's clock) if its holder never comes
// back. Take answers false when another owner holds an unexpired one.
type TurnStore interface {
	Take(ctx context.Context, projectID, functionID, owner string, ttl time.Duration) (bool, error)
	Release(ctx context.Context, projectID, functionID, owner string) error
}

// PostgresTurnStore keeps the leases in function_turns.
type PostgresTurnStore struct {
	db        *sql.DB
	lastSweep atomic.Int64
}

func NewPostgresTurnStore(db *sql.DB) *PostgresTurnStore { return &PostgresTurnStore{db: db} }

// turnSweepEvery is how often a process removes leases whose holder never came back to release them.
const turnSweepEvery = 10 * time.Minute

func (s *PostgresTurnStore) Take(ctx context.Context, projectID, functionID, owner string, ttl time.Duration) (bool, error) {
	result, err := s.db.ExecContext(ctx, `INSERT INTO function_turns (project_id, function_id, owner, expires_at)
		VALUES ($1, $2, $3, now() + make_interval(secs => $4))
		ON CONFLICT (project_id, function_id) DO UPDATE
		SET owner = EXCLUDED.owner, expires_at = EXCLUDED.expires_at
		WHERE function_turns.expires_at < now()`, projectID, functionID, owner, ttl.Seconds())
	if err != nil {
		return false, fmt.Errorf("take function turn: %w", err)
	}
	taken, err := result.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("take function turn: %w", err)
	}
	s.sweepOccasionally(ctx)
	return taken == 1, nil
}

func (s *PostgresTurnStore) Release(ctx context.Context, projectID, functionID, owner string) error {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM function_turns
		WHERE project_id = $1 AND function_id = $2 AND owner = $3`, projectID, functionID, owner); err != nil {
		return fmt.Errorf("release function turn: %w", err)
	}
	return nil
}

// sweepOccasionally removes leases that expired long ago, at most once per turnSweepEvery per process.
func (s *PostgresTurnStore) sweepOccasionally(ctx context.Context) {
	now := time.Now().UnixNano()
	last := s.lastSweep.Load()
	if now-last < int64(turnSweepEvery) || !s.lastSweep.CompareAndSwap(last, now) {
		return
	}
	_, _ = s.db.ExecContext(ctx, `DELETE FROM function_turns WHERE expires_at < now() - interval '1 hour'`)
}
