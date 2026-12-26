package accountdelete

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/lib/pq"
)

const (
	// pastHoldSQL lists deletions the holder asked for that are still not done that long after the request: held by a
	// suspension or an unsent link, or taken over by staff, which never moves the holder's date.
	pastHoldSQL = `SELECT user_id FROM account_deletions WHERE status = 'pending' AND NOT delete_now AND requested_at <= now() - make_interval(secs => $1)
		AND (customer_requested OR (requested_by = 'self' AND (link_owed OR EXISTS (SELECT 1 FROM abuse_suspensions s WHERE s.user_id = account_deletions.user_id)))) ORDER BY user_id`
	// endHoldSQL records a delete-now, as the holder's own does (postgres_expedite.go).
	endHoldSQL = `UPDATE account_deletions SET delete_now = true, due_at = now(), cancel_hash = NULL, confirm_hash = NULL, now_confirm_by = NULL, link_owed = false,
		scheduled_projects = ARRAY(SELECT unnest(scheduled_projects) UNION SELECT unnest($3::text[])) WHERE user_id = $2 AND status = 'pending' AND NOT delete_now AND requested_at <= now() - make_interval(secs => $1)
		AND (customer_requested OR (requested_by = 'self' AND (link_owed OR EXISTS (SELECT 1 FROM abuse_suspensions s WHERE s.user_id = account_deletions.user_id))))`
)

// ExpireHolds ends the holds of deletions asked longer than after ago and names their accounts. Every project of
// the solo orgs becomes the deletion's, so none keeps the account or its backups past the deadline. The database's
// clock judges the time.
func (s *PostgresStore) ExpireHolds(ctx context.Context, after time.Duration) ([]string, error) {
	held, err := s.pastHold(ctx, after)
	if err != nil {
		return nil, err
	}
	var expired []string
	var failed []error
	for _, userID := range held {
		// One account that fails must not keep the others past the deadline.
		ended, err := s.endHold(ctx, userID, after)
		if err != nil {
			failed = append(failed, fmt.Errorf("end the held deletion of %s: %w", userID, err))
		}
		if err == nil && ended {
			expired = append(expired, userID)
		}
	}
	return expired, errors.Join(failed...)
}

func (s *PostgresStore) pastHold(ctx context.Context, after time.Duration) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, pastHoldSQL, after.Seconds())
	if err != nil {
		return nil, fmt.Errorf("list held deletions: %w", err)
	}
	defer rows.Close()
	var held []string
	for rows.Next() {
		var userID string
		if err := rows.Scan(&userID); err != nil {
			return nil, err
		}
		held = append(held, userID)
	}
	return held, rows.Err()
}

func (s *PostgresStore) endHold(ctx context.Context, userID string, after time.Duration) (bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	// A rollback after the commit does nothing.
	defer func() { _ = tx.Rollback() }()
	// The locks a request takes, so the orgs cannot change between the read and the record.
	holdings, _, err := readHoldings(ctx, tx, userID, true)
	if err != nil {
		return false, err
	}
	// A delete-now would end the way back for good, and the purge never removes an organization somebody else
	// uses: leave it held, where the stuck-deletion list shows it.
	if len(holdings.SharedOrgs()) > 0 {
		return false, nil
	}
	projects := []string{}
	for _, project := range holdings.Projects {
		projects = append(projects, project.ID)
	}
	result, err := tx.ExecContext(ctx, endHoldSQL, after.Seconds(), userID, pq.Array(projects))
	if err != nil {
		return false, err
	}
	ended, err := result.RowsAffected()
	if err != nil {
		return false, err
	}
	return ended == 1, tx.Commit()
}
