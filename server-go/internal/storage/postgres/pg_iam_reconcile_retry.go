package postgres

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// ErrIAMMirrorIncomplete means the reconcile ended with mirror rows still out of step.
var ErrIAMMirrorIncomplete = errors.New("IAM mirror still differs from the members' roles")

// Variables so a test can shorten the pause.
var (
	iamMirrorPause    = 200 * time.Millisecond
	iamMirrorPauseMax = 5 * time.Second
)

// Read without any lock, so a row a write holds is still counted.
const remainingMirrorSQL = `SELECT
	(SELECT count(*) FROM org_members m
		JOIN orgs o ON o.id = m.org_id
		JOIN users u ON u.id = m.user_id
		WHERE iam_managed_policy_for_role(m.role) IS NOT NULL AND NOT EXISTS (
			SELECT 1 FROM iam_attachments a
			WHERE a.org_id = m.org_id AND a.user_id = m.user_id AND a.source = 'mirror')),
	(SELECT count(*) FROM iam_attachments a
		WHERE a.source = 'mirror' AND NOT EXISTS (
			SELECT 1 FROM org_members m
			WHERE m.org_id = a.org_id AND m.user_id = a.user_id AND iam_managed_policy_for_role(m.role) = a.managed_policy))`

// ReconcileIAMMirror makes the mirror attachments agree with org_members.role,
// which wins. It touches mirror rows only. A pass skips rows a write holds and
// stops at its first error, so the whole pass repeats after a growing pause
// until nothing is left wrong or ctx ends. It returns the drift repaired over
// all passes, with ErrIAMMirrorIncomplete or the last error if rows remain.
func (s *Store) ReconcileIAMMirror(ctx context.Context) (IAMDrift, error) {
	var total IAMDrift
	pause := iamMirrorPause
	for {
		drift, err := s.reconcilePass(ctx)
		total.Missing += drift.Missing
		total.Stale += drift.Stale
		if err == nil {
			err = s.remainingMirrorDrift(ctx)
		}
		if err == nil {
			return total, nil
		}
		if !sleepCtx(ctx, pause) {
			return total, endedUndone(err)
		}
		pause = min(pause*2, iamMirrorPauseMax)
	}
}

// endedUndone marks a run the deadline cut short as incomplete, whatever the pass it cut was doing.
func endedUndone(err error) error {
	if errors.Is(err, ErrIAMMirrorIncomplete) {
		return err
	}
	return fmt.Errorf("%w: %w", ErrIAMMirrorIncomplete, err)
}

func (s *Store) remainingMirrorDrift(ctx context.Context) error {
	var missing, stale int
	if err := s.db.QueryRowContext(ctx, remainingMirrorSQL).Scan(&missing, &stale); err != nil {
		return fmt.Errorf("count the IAM mirror drift left: %w", err)
	}
	if missing+stale > 0 {
		return fmt.Errorf("%w: %d missing and %d stale", ErrIAMMirrorIncomplete, missing, stale)
	}
	return nil
}

// sleepCtx reports false when ctx ended before the pause did.
func sleepCtx(ctx context.Context, pause time.Duration) bool {
	timer := time.NewTimer(pause)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}
