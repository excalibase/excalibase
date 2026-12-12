package sshkeys

import (
	"context"
	"database/sql"
	"fmt"
	"strconv"
	"time"
)

// KeyChangesPage is the most changed rows one pull serves; a pull with more
// behind its cursor gets a full snapshot instead.
const KeyChangesPage = 5000

// Whole literal statements, not built from parts. Both read the watermark and
// the rows in one statement, so they come from one snapshot. Below the
// snapshot's xmin every transaction has ended, so no stamped row can still
// appear there: a cursor at xmin never passes a row that commits late. A
// change pull serves every committed row from the cursor up, not only those
// below xmin, so a transaction left open does not delay a revoke; the rows at
// or above xmin come again on the next pull, which is harmless because each
// row is the key's whole current state, and they are bounded by one page.
const (
	keyChangesSQL  = `SELECT m.watermark::text, k.id, k.fingerprint_sha256, k.expires_at, k.revoked FROM (SELECT pg_snapshot_xmin(pg_current_snapshot()) AS watermark) AS m LEFT JOIN LATERAL (SELECT id, fingerprint_sha256, expires_at, revoked_at IS NOT NULL AS revoked FROM ssh_keys WHERE change_xid >= $1::text::xid8 ORDER BY change_xid, id LIMIT $2) AS k ON true`
	keySnapshotSQL = `SELECT m.watermark::text, k.id, k.fingerprint_sha256, k.expires_at, false FROM (SELECT pg_snapshot_xmin(pg_current_snapshot()) AS watermark) AS m LEFT JOIN LATERAL (SELECT id, fingerprint_sha256, expires_at FROM ssh_keys WHERE revoked_at IS NULL AND (expires_at IS NULL OR expires_at > now()) ORDER BY id) AS k ON true`
)

// KeyChange is one key as the bastion's copy needs it: public data only.
type KeyChange struct {
	ID          string
	Fingerprint string
	ExpiresAt   *time.Time
	// Revoked marks a tombstone: drop the key from the copy.
	Revoked bool
}

// KeyList answers one pull. A snapshot replaces the whole copy; otherwise the
// keys are changes to apply in order. Cursor is the next pull's after.
type KeyList struct {
	Cursor   string
	Snapshot bool
	Keys     []KeyChange
}

// KeysAfter serves the keys changed since the after watermark, or every active
// key when after is empty, not ours, ahead of the database, or too far behind.
func (s *PostgresStore) KeysAfter(ctx context.Context, after string) (KeyList, error) {
	from, err := strconv.ParseUint(after, 10, 64)
	if err != nil || from == 0 {
		return s.keySnapshot(ctx)
	}
	watermark, keys, err := s.readKeys(ctx, keyChangesSQL, strconv.FormatUint(from, 10), KeyChangesPage+1)
	if err != nil {
		return KeyList{}, err
	}
	if from > watermark || len(keys) > KeyChangesPage {
		return s.keySnapshot(ctx)
	}
	return KeyList{Cursor: strconv.FormatUint(watermark, 10), Keys: keys}, nil
}

func (s *PostgresStore) keySnapshot(ctx context.Context) (KeyList, error) {
	watermark, keys, err := s.readKeys(ctx, keySnapshotSQL)
	if err != nil {
		return KeyList{}, err
	}
	return KeyList{Cursor: strconv.FormatUint(watermark, 10), Snapshot: true, Keys: keys}, nil
}

func (s *PostgresStore) readKeys(ctx context.Context, query string, args ...any) (uint64, []KeyChange, error) {
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return 0, nil, fmt.Errorf("read ssh key changes: %w", err)
	}
	defer rows.Close()
	var watermark uint64
	keys := []KeyChange{}
	for rows.Next() {
		var id, fingerprint sql.NullString
		var expires sql.NullTime
		var revoked sql.NullBool
		if err := rows.Scan(&watermark, &id, &fingerprint, &expires, &revoked); err != nil {
			return 0, nil, fmt.Errorf("scan ssh key change: %w", err)
		}
		if !id.Valid {
			continue
		}
		keys = append(keys, KeyChange{ID: id.String, Fingerprint: fingerprint.String, ExpiresAt: utcOrNil(expires), Revoked: revoked.Bool})
	}
	if err := rows.Err(); err != nil {
		return 0, nil, fmt.Errorf("read ssh key changes: %w", err)
	}
	return watermark, keys, nil
}
