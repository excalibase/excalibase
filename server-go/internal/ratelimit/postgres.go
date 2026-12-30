package ratelimit

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	"github.com/lib/pq"
)

// The window ends when the database's clock says so, so replicas whose own clocks differ
// still agree. The upsert's WHERE skips the update when the window is live and full; the row
// lock the conflict takes serialises concurrent hits on one key, so the limit holds however many
// replicas count at once. One statement answers both cases: the counted hit, or (when the
// upsert did nothing) the window that refused it.
const (
	takeSQL = `WITH taken AS (
  INSERT INTO shared_rate_limits AS c (key, hits, window_start, expires_at)
  VALUES ($1, 1, now(), now() + make_interval(secs => $3))
  ON CONFLICT (key) DO UPDATE SET
    hits = CASE WHEN c.expires_at <= now() THEN 1 ELSE c.hits + 1 END,
    window_start = CASE WHEN c.expires_at <= now() THEN now() ELSE c.window_start END,
    expires_at = CASE WHEN c.expires_at <= now() THEN now() + make_interval(secs => $3) ELSE c.expires_at END
  WHERE c.expires_at <= now() OR c.hits < $2
  RETURNING hits, window_start
)
SELECT hits, window_start, true FROM taken
UNION ALL
SELECT hits, window_start, false FROM shared_rate_limits WHERE key = $1 AND NOT EXISTS (SELECT 1 FROM taken)`

	peekSQL = `SELECT hits, window_start FROM shared_rate_limits WHERE key = $1 AND expires_at > now()`

	refundSQL = `UPDATE shared_rate_limits SET hits = GREATEST(hits - 1, 0)
WHERE key = $1 AND window_start = $2 AND expires_at > now()`

	clearSQL = `DELETE FROM shared_rate_limits WHERE key = ANY($1)`

	sweepSQL = `DELETE FROM shared_rate_limits WHERE key IN (
  SELECT key FROM shared_rate_limits WHERE expires_at <= now() ORDER BY expires_at LIMIT $1)`
)

// sweepBatch bounds one delete, so a sweep never holds a long lock; sweepMaxBatches bounds one run.
const (
	sweepBatch      = 1000
	sweepMaxBatches = 100
)

// Postgres counts in the platform database, one round trip per hit.
type Postgres struct {
	db *sql.DB
}

// NewPostgres counts in db's shared_rate_limits table.
func NewPostgres(db *sql.DB) *Postgres { return &Postgres{db: db} }

// storedKey is the key as the table holds it: a hash, so a long username or any other input
// fits an index entry and the table never keeps what a person typed.
func storedKey(key string) string {
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:])
}

// Take implements Counter. A refused hit is not an error: Allowed is false, Hits is the limit
// (WindowStart is zero when the refusing window was created by a concurrent hit).
func (p *Postgres) Take(ctx context.Context, key string, limit int, window time.Duration) (Result, error) {
	var res Result
	err := p.db.QueryRowContext(ctx, takeSQL, storedKey(key), limit, window.Seconds()).Scan(&res.Hits, &res.WindowStart, &res.Allowed)
	if errors.Is(err, sql.ErrNoRows) {
		// The upsert did nothing because the window is full, but the row was inserted by a hit
		// racing this one after our snapshot, so the fallback did not see it: that is a refusal,
		// and it names no window.
		return Result{Hits: limit}, nil
	}
	if err != nil {
		return Result{}, fmt.Errorf("ratelimit: count hit: %w", err)
	}
	return res, nil
}

// Peek implements Counter.
func (p *Postgres) Peek(ctx context.Context, key string, limit int, _ time.Duration) (Result, error) {
	var res Result
	err := p.db.QueryRowContext(ctx, peekSQL, storedKey(key)).Scan(&res.Hits, &res.WindowStart)
	if errors.Is(err, sql.ErrNoRows) {
		return Result{Allowed: true}, nil
	}
	if err != nil {
		return Result{}, fmt.Errorf("ratelimit: read count: %w", err)
	}
	res.Allowed = res.Hits < limit
	return res, nil
}

// Refund implements Counter.
func (p *Postgres) Refund(ctx context.Context, key string, windowStart time.Time) error {
	if _, err := p.db.ExecContext(ctx, refundSQL, storedKey(key), windowStart); err != nil {
		return fmt.Errorf("ratelimit: refund: %w", err)
	}
	return nil
}

// Clear implements Counter.
func (p *Postgres) Clear(ctx context.Context, keys ...string) error {
	stored := make([]string, len(keys))
	for i, key := range keys {
		stored[i] = storedKey(key)
	}
	if _, err := p.db.ExecContext(ctx, clearSQL, pq.Array(stored)); err != nil {
		return fmt.Errorf("ratelimit: clear: %w", err)
	}
	return nil
}

// Sweep deletes windows that have ended, in batches, and says how many. Only the leader calls it.
func (p *Postgres) Sweep(ctx context.Context) (int64, error) {
	var total int64
	for range sweepMaxBatches {
		res, err := p.db.ExecContext(ctx, sweepSQL, sweepBatch)
		if err != nil {
			return total, fmt.Errorf("ratelimit: sweep: %w", err)
		}
		n, err := res.RowsAffected()
		if err != nil {
			return total, errors.Join(err)
		}
		total += n
		if n < sweepBatch {
			break
		}
	}
	return total, nil
}
