package postgres

import (
	"context"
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

// The two statements never wait for a row lock: a row a membership write holds
// is skipped, because that write rewrites the mirror itself, and waiting could
// close a cycle with a cascade that deletes rows in another order. The stale
// statement runs first, so a person briefly has no mirror row rather than two.
const staleMirrorSQL = `WITH gone AS (
	DELETE FROM iam_attachments WHERE id IN (
		SELECT a.id FROM iam_attachments a
		WHERE a.source = 'mirror' AND NOT EXISTS (
			SELECT 1 FROM org_members m
			WHERE m.org_id = a.org_id AND m.user_id = a.user_id AND iam_managed_policy_for_role(m.role) = a.managed_policy)
		FOR UPDATE OF a SKIP LOCKED)
	RETURNING 1)
SELECT count(*) FROM gone`

// The member row is share-locked before its mirror row is written, so a
// removal or demotion that commits meanwhile either waits for this statement
// and then removes what it wrote, or is seen here and skipped.
const missingMirrorSQL = `WITH wanted AS (
	SELECT m.org_id, m.user_id, iam_managed_policy_for_role(m.role) AS managed_policy
	FROM org_members m
	WHERE iam_managed_policy_for_role(m.role) IS NOT NULL AND NOT EXISTS (
		SELECT 1 FROM iam_attachments a
		WHERE a.org_id = m.org_id AND a.user_id = m.user_id AND a.source = 'mirror')
	ORDER BY m.org_id, m.user_id
	FOR SHARE OF m SKIP LOCKED),
added AS (
	INSERT INTO iam_attachments (org_id, user_id, managed_policy, scope, source)
	SELECT org_id, user_id, managed_policy, '*', 'mirror' FROM wanted
	ON CONFLICT DO NOTHING
	RETURNING 1)
SELECT count(*) FROM added`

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
	if err := s.db.QueryRowContext(ctx, staleMirrorSQL).Scan(&drift.Stale); err != nil {
		return drift, fmt.Errorf("remove stale mirror attachments: %w", err)
	}
	if err := s.db.QueryRowContext(ctx, missingMirrorSQL).Scan(&drift.Missing); err != nil {
		return drift, fmt.Errorf("add missing mirror attachments: %w", err)
	}
	return drift, nil
}
