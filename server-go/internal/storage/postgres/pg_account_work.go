package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/excalibase/provisioning-poc/internal/adminconsole"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// onAccount is the one way to write what a suspension or a release keeps: it takes the account's row first and reads
// its standing in a statement of its own, so nothing is written for a standing that has changed.
func (a *AdminConsole) onAccount(ctx context.Context, userID string, work func(tx *sql.Tx, suspended bool) error) error {
	return a.inTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `SELECT 1 FROM users WHERE id = $1 FOR NO KEY UPDATE`, userID); err != nil {
			return fmt.Errorf("lock account: %w", err)
		}
		var suspended bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM abuse_suspensions WHERE user_id = $1)`, userID).Scan(&suspended); err != nil {
			return fmt.Errorf("read the standing: %w", err)
		}
		return work(tx, suspended)
	})
}

// noteAccountWorkTx says in the caller's transaction that the account has to be closed or opened. A run under way
// is told to run again. The row stays until no step begun before it, for the other standing, can land any more.
func noteAccountWorkTx(ctx context.Context, tx *sql.Tx, kind, userID string, in time.Duration) error {
	_, err := tx.ExecContext(ctx, `
		INSERT INTO due_work (kind, project_id, due_at, keep_until, updated_at)
		VALUES ($1, $2, clock_timestamp() + make_interval(secs => $3), clock_timestamp() + make_interval(secs => $4), clock_timestamp())
		ON CONFLICT (kind, project_id) DO UPDATE SET
			due_at = CASE WHEN due_work.lease_owner IS NULL THEN LEAST(due_work.due_at, EXCLUDED.due_at) ELSE due_work.due_at END,
			wake_due = CASE WHEN due_work.lease_owner IS NULL THEN due_work.wake_due
				ELSE LEAST(COALESCE(due_work.wake_due, EXCLUDED.due_at), EXCLUDED.due_at) END,
			keep_until = GREATEST(due_work.keep_until, EXCLUDED.keep_until), updated_at = EXCLUDED.updated_at`,
		kind, userID, in.Seconds(), adminconsole.SettleAfter.Seconds())
	if err != nil {
		return fmt.Errorf("note the account's work: %w", err)
	}
	// The row of the other standing is out of date. One that is held stays: its holder finds that out and ends it.
	if _, err := tx.ExecContext(ctx, `DELETE FROM due_work WHERE kind IN ('account_close', 'account_open') AND kind <> $1
		AND project_id = $2 AND lease_owner IS NULL`, kind, userID); err != nil {
		return fmt.Errorf("drop the account's earlier work: %w", err)
	}
	return nil
}

// NoteStop records that a stop landed on a released account, so it is opened again even if this server dies.
func (a *AdminConsole) NoteStop(ctx context.Context, userID string) error {
	return a.noteIf(ctx, userID, false, storage.DueAccountOpen)
}

// NoteOpening records that an opening landed on a suspended account, so it is closed again whatever this server manages.
func (a *AdminConsole) NoteOpening(ctx context.Context, userID string) error {
	return a.noteIf(ctx, userID, true, storage.DueAccountClose)
}

func (a *AdminConsole) noteIf(ctx context.Context, userID string, standing bool, kind string) error {
	return a.onAccount(ctx, userID, func(tx *sql.Tx, suspended bool) error {
		if suspended != standing {
			return nil
		}
		return noteAccountWorkTx(ctx, tx, kind, userID, adminconsole.FinishQuiet)
	})
}

// CountFailedStart counts a start that came to nothing and says when the next may be, unless the account was suspended
// again: that starts over. An app given up keeps its row, for staff's next click on release.
func (a *AdminConsole) CountFailedStart(ctx context.Context, userID, projectID, appID string, refused bool) (givenUp bool, err error) {
	err = a.onAccount(ctx, userID, func(tx *sql.Tx, suspended bool) error {
		if suspended {
			return nil
		}
		var starts, refusals int
		err := tx.QueryRowContext(ctx, `UPDATE abuse_suspension_apps SET failed_starts = failed_starts + 1, refused_starts = refused_starts + $4::boolean::int
			WHERE user_id = $1 AND project_id = $2 AND app_id = $3 RETURNING failed_starts, refused_starts`, userID, projectID, appID, refused).Scan(&starts, &refusals)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		rest, owed := adminconsole.NextStart(starts, refusals)
		givenUp = !owed
		_, err = tx.ExecContext(ctx, `UPDATE abuse_suspension_apps SET start_after = CASE WHEN $4 THEN clock_timestamp() + make_interval(secs => $5) ELSE 'infinity' END
			WHERE user_id = $1 AND project_id = $2 AND app_id = $3`, userID, projectID, appID, owed, rest.Seconds())
		return err
	})
	return givenUp && err == nil, err
}

// startOver forgets the failed starts of the account's apps: a new click tries them all again, also those given up.
func startOver(ctx context.Context, tx *sql.Tx, userID string) error {
	_, err := tx.ExecContext(ctx, `UPDATE abuse_suspension_apps SET failed_starts = 0, refused_starts = 0, start_after = NULL WHERE user_id = $1 AND failed_starts > 0`, userID)
	if err != nil {
		return fmt.Errorf("start the tries over: %w", err)
	}
	return nil
}

// HandOver notes the work the account's standing asks for, for a row that was made for the other one.
func (a *AdminConsole) HandOver(ctx context.Context, userID string) error {
	return a.onAccount(ctx, userID, func(tx *sql.Tx, suspended bool) error {
		kind := storage.DueAccountOpen
		if suspended {
			kind = storage.DueAccountClose
		}
		return noteAccountWorkTx(ctx, tx, kind, userID, 0)
	})
}

// FinishWork removes a row its holder has done, and with a release's row the apps it had to start. A row that was
// noted again meanwhile, or that must stay longer, is kept: again is when it is due.
func (a *AdminConsole) FinishWork(ctx context.Context, kind, userID, owner string) (done bool, again time.Time, err error) {
	err = a.onAccount(ctx, userID, func(tx *sql.Tx, suspended bool) error {
		removed, err := tx.ExecContext(ctx, `DELETE FROM due_work WHERE kind = $1 AND project_id = $2 AND lease_owner = $3
			AND wake_due IS NULL AND (keep_until IS NULL OR keep_until <= clock_timestamp())`, kind, userID, owner)
		if err != nil {
			return err
		}
		n, err := removed.RowsAffected()
		if err != nil {
			return err
		}
		if n == 0 {
			return tx.QueryRowContext(ctx, `SELECT COALESCE(max(keep_until), clock_timestamp()) FROM due_work
				WHERE kind = $1 AND project_id = $2`, kind, userID).Scan(&again)
		}
		done = true
		if kind != storage.DueAccountOpen || suspended {
			return nil
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM abuse_suspension_apps WHERE user_id = $1 AND start_after IS DISTINCT FROM 'infinity'`, userID); err != nil {
			return fmt.Errorf("forget the released apps: %w", err)
		}
		return nil
	})
	return done, again, err
}

// OwesStart says whether a release still has to start the app: not while the account is suspended, nor once given up, nor
// for a row an older server's release left behind, which no pass works on.
func (a *AdminConsole) OwesStart(ctx context.Context, projectID, appID string) (bool, error) {
	var owed bool
	err := a.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM abuse_suspension_apps o WHERE o.project_id = $1 AND o.app_id = $2
		AND o.start_after IS DISTINCT FROM 'infinity' AND EXISTS (SELECT 1 FROM due_work w WHERE w.kind = 'account_open' AND w.project_id = o.user_id)
		AND NOT EXISTS (SELECT 1 FROM abuse_suspensions s WHERE s.user_id = o.user_id))`, projectID, appID).Scan(&owed)
	return owed, err
}
