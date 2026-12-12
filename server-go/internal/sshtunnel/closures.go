package sshtunnel

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/lib/pq"
)

// closurePage is the most closure rows one poll reads; a poll with more
// behind its cursor is told to recheck all its tunnels instead.
const closurePage = 1000

// Whole literal statements, not built from parts.
const (
	closePushedSQL    = `UPDATE ssh_tunnel_sessions AS s SET closed_at = now(), close_reason = c.reason FROM unnest($1::text[], $2::text[]) AS c(id, reason) WHERE s.id = c.id AND s.closed_at IS NULL RETURNING s.id`
	recordClosuresSQL = `INSERT INTO ssh_tunnel_closures (session_ids, reason) VALUES ($1, $2)`
	recordResyncSQL   = `INSERT INTO ssh_tunnel_closures (session_ids, reason, resync) VALUES ('{}', $1, true)`
	// Below the snapshot's xmin every transaction has ended, so no row can still appear there: a cursor
	// at xmin never passes a row, even one with a lower id whose transaction commits later.
	closuresAfterSQL = `SELECT m.watermark::text, m.pruned::text, c.id, c.session_ids, COALESCE(c.resync, false) FROM (SELECT pg_snapshot_xmin(pg_current_snapshot()) AS watermark, COALESCE((SELECT pruned_through FROM ssh_tunnel_closure_horizon), '0'::xid8) AS pruned) AS m LEFT JOIN LATERAL (SELECT id, session_ids, resync FROM ssh_tunnel_closures WHERE created_xid >= $1::text::xid8 AND created_xid < m.watermark ORDER BY created_xid, id LIMIT $2) AS c ON true`
	// Only rows already below the watermark go, so the horizon never passes a cursor still waiting behind an open transaction.
	purgeClosuresSQL = `WITH gone AS (DELETE FROM ssh_tunnel_closures WHERE created_at < $1 AND created_xid < pg_snapshot_xmin(pg_current_snapshot()) RETURNING created_xid), horizon AS (UPDATE ssh_tunnel_closure_horizon SET pruned_through = GREATEST(pruned_through, (SELECT created_xid FROM gone ORDER BY created_xid DESC LIMIT 1)) WHERE EXISTS (SELECT 1 FROM gone)) SELECT count(*) FROM gone`
)

// CloseAndRecord closes the sessions still open and records those it closed,
// in one transaction, for every replica's long-poll to serve. A session
// another replica closed first is left out, so each closure is recorded once.
func (s *PostgresStore) CloseAndRecord(ctx context.Context, closes []Close, reason string) ([]string, error) {
	if len(closes) == 0 {
		return nil, nil
	}
	ids, reasons := make([]string, len(closes)), make([]string, len(closes))
	for i, c := range closes {
		ids[i], reasons[i] = c.SessionID, c.Reason
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin ssh push close: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	closed, err := closeReturning(ctx, tx, ids, reasons)
	if err != nil {
		return nil, err
	}
	if len(closed) > 0 {
		if _, err := tx.ExecContext(ctx, recordClosuresSQL, pq.Array(closed), reason); err != nil {
			return nil, fmt.Errorf("record ssh closures: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit ssh push close: %w", err)
	}
	return closed, nil
}

func closeReturning(ctx context.Context, tx *sql.Tx, ids, reasons []string) ([]string, error) {
	rows, err := tx.QueryContext(ctx, closePushedSQL, pq.Array(ids), pq.Array(reasons))
	if err != nil {
		return nil, fmt.Errorf("close ssh sessions: %w", err)
	}
	defer rows.Close()
	var closed []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("scan closed ssh session: %w", err)
		}
		closed = append(closed, id)
	}
	return closed, rows.Err()
}

// RecordResync records that every poll must recheck all its tunnels.
func (s *PostgresStore) RecordResync(ctx context.Context, reason string) error {
	if _, err := s.db.ExecContext(ctx, recordResyncSQL, reason); err != nil {
		return fmt.Errorf("record ssh resync: %w", err)
	}
	return nil
}

// closurePageRead is one read of the closure log.
type closurePageRead struct {
	watermark, pruned uint64
	ids               []string
	rows              int
	resync            bool
}

// ClosuresAfter answers a poll. The cursor is a transaction id watermark: the
// poll gets the rows of every transaction from the cursor up to the
// snapshot's xmin, and the xmin is its next cursor. A missing or foreign
// cursor, one the sweeper has removed rows behind, a recorded resync or more
// rows than a page all ask for a full recheck.
func (s *PostgresStore) ClosuresAfter(ctx context.Context, after string) (Batch, error) {
	from, err := strconv.ParseUint(after, 10, 64)
	known := err == nil
	read, err := s.readClosures(ctx, from)
	if err != nil {
		return Batch{}, err
	}
	resync := !known || from > read.watermark || from <= read.pruned || read.rows > closurePage || read.resync
	return Batch{Close: read.ids, Cursor: strconv.FormatUint(read.watermark, 10), Resync: resync}, nil
}

func (s *PostgresStore) readClosures(ctx context.Context, from uint64) (closurePageRead, error) {
	rows, err := s.db.QueryContext(ctx, closuresAfterSQL, strconv.FormatUint(from, 10), closurePage+1)
	if err != nil {
		return closurePageRead{}, fmt.Errorf("read ssh closures: %w", err)
	}
	defer rows.Close()
	var read closurePageRead
	for rows.Next() {
		var id sql.NullInt64
		var sessionIDs pq.StringArray
		var resync bool
		if err := rows.Scan(&read.watermark, &read.pruned, &id, &sessionIDs, &resync); err != nil {
			return closurePageRead{}, fmt.Errorf("scan ssh closure: %w", err)
		}
		if !id.Valid {
			continue
		}
		read.rows++
		read.resync = read.resync || resync
		for _, sessionID := range sessionIDs {
			if !slices.Contains(read.ids, sessionID) {
				read.ids = append(read.ids, sessionID)
			}
		}
	}
	return read, rows.Err()
}

// purgeClosures removes closures older than before and moves the horizon past them.
func (s *PostgresStore) purgeClosures(ctx context.Context, before time.Time) (int64, error) {
	var removed int64
	if err := s.db.QueryRowContext(ctx, purgeClosuresSQL, before).Scan(&removed); err != nil {
		return 0, err
	}
	return removed, nil
}
