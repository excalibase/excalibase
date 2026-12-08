package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/excalibase/provisioning-poc/internal/storage"
)

// iamMirrorLockKey serialises the reconcile across replicas.
const iamMirrorLockKey int64 = 0x6961_6d6d_6972_c0de

const (
	iamMirrorLockWait  = 30 * time.Second
	iamMirrorLockRetry = 250 * time.Millisecond
)

// IAMDrift is what the reconcile found before it repaired: mirror rows that
// were missing and mirror rows that no membership backs.
type IAMDrift struct {
	Missing int
	Stale   int
}

// Total is every row the repair touched.
func (d IAMDrift) Total() int { return d.Missing + d.Stale }

// Neither statement ever waits for a row lock: a row a write holds is skipped, because that write
// rewrites the mirror itself, and waiting could close a cycle with a cascade that deletes rows in
// another order. Each runs in batches, one short transaction apiece, walking a key cursor so a skipped
// row cannot repeat. The stale statement runs first, so a person briefly has no mirror row rather than two.
const staleMirrorSQL = `WITH picked AS (
	SELECT a.id FROM iam_attachments a
	WHERE a.id > $1 AND a.source = 'mirror' AND NOT EXISTS (
		SELECT 1 FROM org_members m
		WHERE m.org_id = a.org_id AND m.user_id = a.user_id AND iam_managed_policy_for_role(m.role) = a.managed_policy)
	ORDER BY a.id LIMIT $2
	FOR UPDATE OF a SKIP LOCKED),
gone AS (DELETE FROM iam_attachments WHERE id IN (SELECT id FROM picked) RETURNING 1)
SELECT l.id, (SELECT count(*) FROM gone) FROM (SELECT id FROM picked ORDER BY id DESC LIMIT 1) l`

// The parents are locked with the member, each clause skipping what is locked: a delete of the user or
// the org holds that row, so its member is left alone instead of waiting in a cycle with the insert's
// foreign-key checks. Once this statement holds KEY SHARE on a parent, those checks never wait.
const missingMirrorSQL = `WITH wanted AS (
	SELECT m.org_id, m.user_id, iam_managed_policy_for_role(m.role) AS managed_policy
	FROM org_members m
	JOIN orgs o ON o.id = m.org_id
	JOIN users u ON u.id = m.user_id
	WHERE (m.org_id, m.user_id) > ($1, $2) AND iam_managed_policy_for_role(m.role) IS NOT NULL AND NOT EXISTS (
		SELECT 1 FROM iam_attachments a
		WHERE a.org_id = m.org_id AND a.user_id = m.user_id AND a.source = 'mirror')
	ORDER BY m.org_id, m.user_id LIMIT $3
	FOR SHARE OF m SKIP LOCKED
	FOR KEY SHARE OF o, u SKIP LOCKED),
added AS (
	INSERT INTO iam_attachments (org_id, user_id, managed_policy, scope, source)
	SELECT org_id, user_id, managed_policy, '*', 'mirror' FROM wanted
	ON CONFLICT DO NOTHING
	RETURNING 1)
SELECT l.org_id, l.user_id, (SELECT count(*) FROM added)
FROM (SELECT org_id, user_id FROM wanted ORDER BY org_id DESC, user_id DESC LIMIT 1) l`

// ReconcileIAMMirror makes the mirror attachments agree with org_members.role,
// which wins. It touches mirror rows only and returns the drift it repaired.
// Replicas take turns under one advisory lock.
func (s *Store) ReconcileIAMMirror(ctx context.Context) (IAMDrift, error) {
	release, err := storage.HoldWait(ctx, s.LeaderLock(iamMirrorLockKey), iamMirrorLockWait, iamMirrorLockRetry)
	if err != nil {
		return IAMDrift{}, fmt.Errorf("lock the IAM mirror reconcile: %w", err)
	}
	defer release()
	var drift IAMDrift
	if drift.Stale, err = s.sweepStale(ctx); err != nil {
		return drift, fmt.Errorf("remove stale mirror attachments: %w", err)
	}
	if drift.Missing, err = s.sweepMissing(ctx); err != nil {
		return drift, fmt.Errorf("add missing mirror attachments: %w", err)
	}
	return drift, nil
}

// iamMirrorBatchSize is a variable so a test can force several batches.
var iamMirrorBatchSize = 500

func (s *Store) sweepStale(ctx context.Context) (int, error) {
	total, cursor := 0, int64(0)
	for {
		var count int
		next := cursor
		found, err := s.batch(ctx, staleMirrorSQL, []any{cursor, iamMirrorBatchSize}, &next, &count)
		if err != nil || !found {
			return total, err
		}
		total, cursor = total+count, next
	}
}

func (s *Store) sweepMissing(ctx context.Context) (int, error) {
	total, org, user := 0, "", ""
	for {
		var count int
		nextOrg, nextUser := org, user
		found, err := s.batch(ctx, missingMirrorSQL, []any{org, user, iamMirrorBatchSize}, &nextOrg, &nextUser, &count)
		if err != nil || !found {
			return total, err
		}
		total, org, user = total+count, nextOrg, nextUser
	}
}

// batch runs one statement in its own short transaction. found is false when it picked no row.
func (s *Store) batch(ctx context.Context, query string, args []any, dest ...any) (bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback() }()
	// Below deadlock_timeout: if a wait ever formed, the reconcile gives up, never a customer's write.
	if _, err := tx.ExecContext(ctx, `SET LOCAL lock_timeout = '200ms'`); err != nil {
		return false, err
	}
	err = tx.QueryRowContext(ctx, query, args...).Scan(dest...)
	if errors.Is(err, sql.ErrNoRows) {
		return false, tx.Commit()
	}
	if err != nil {
		return false, err
	}
	return true, tx.Commit()
}
