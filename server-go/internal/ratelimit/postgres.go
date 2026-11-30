package ratelimit

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/lib/pq"
)

// The window ends when the database's clock says so, so replicas whose own clocks differ
// still agree. A refused hit changes nothing: the DO UPDATE is skipped by its WHERE, no row
// comes back, and that is the refusal. The row lock the conflict takes serialises concurrent
// hits on one key, so the limit holds however many replicas count at once.
const (
	takeSQL = `INSERT INTO shared_rate_limits AS c (key, hits, window_start, window_secs)
VALUES ($1, 1, now(), $3)
ON CONFLICT (key) DO UPDATE SET
  hits = CASE WHEN c.window_start + make_interval(secs => c.window_secs) <= now() THEN 1 ELSE c.hits + 1 END,
  window_start = CASE WHEN c.window_start + make_interval(secs => c.window_secs) <= now() THEN now() ELSE c.window_start END,
  window_secs = $3
WHERE c.window_start + make_interval(secs => c.window_secs) <= now() OR c.hits < $2
RETURNING hits`

	refundSQL = `UPDATE shared_rate_limits AS c SET hits = GREATEST(c.hits - 1, 0)
WHERE key = $1 AND c.window_start + make_interval(secs => c.window_secs) > now()`

	clearSQL = `DELETE FROM shared_rate_limits WHERE key = ANY($1)`

	sweepSQL = `DELETE FROM shared_rate_limits AS c WHERE c.window_start + make_interval(secs => c.window_secs) <= now()`
)

// Postgres counts in the platform database, one round trip per hit.
type Postgres struct {
	db *sql.DB
}

// NewPostgres counts in db's shared_rate_limits table.
func NewPostgres(db *sql.DB) *Postgres { return &Postgres{db: db} }

// Take implements Counter.
func (p *Postgres) Take(ctx context.Context, key string, limit int, window time.Duration) (Result, error) {
	var hits int
	err := p.db.QueryRowContext(ctx, takeSQL, key, limit, window.Seconds()).Scan(&hits)
	if err == nil {
		return Result{Allowed: true, Hits: hits}, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return Result{}, fmt.Errorf("ratelimit: count hit: %w", err)
	}
	return Result{Hits: limit}, nil
}

// Refund implements Counter.
func (p *Postgres) Refund(ctx context.Context, key string) error {
	if _, err := p.db.ExecContext(ctx, refundSQL, key); err != nil {
		return fmt.Errorf("ratelimit: refund: %w", err)
	}
	return nil
}

// Clear implements Counter.
func (p *Postgres) Clear(ctx context.Context, keys ...string) error {
	if _, err := p.db.ExecContext(ctx, clearSQL, pq.Array(keys)); err != nil {
		return fmt.Errorf("ratelimit: clear: %w", err)
	}
	return nil
}

// Sweep deletes windows that have ended and says how many. Only the leader calls it.
func (p *Postgres) Sweep(ctx context.Context) (int64, error) {
	res, err := p.db.ExecContext(ctx, sweepSQL)
	if err != nil {
		return 0, fmt.Errorf("ratelimit: sweep: %w", err)
	}
	return res.RowsAffected()
}
