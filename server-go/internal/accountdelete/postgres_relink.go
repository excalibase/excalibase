package accountdelete

import (
	"context"
	"fmt"
	"time"
)

const (
	// Both read a holder's own waiting deletion owed a new cancel link: there is no countdown until one is sent, and
	// the old link works until then. A suspended account is left out: it is mailed once the suspension is lifted.
	owedLinksSQL      = `SELECT user_id, (SELECT COALESCE(email, '') FROM users u WHERE u.id = account_deletions.user_id), requested_at FROM account_deletions WHERE status = 'pending' AND requested_by = 'self' AND NOT delete_now AND link_owed AND NOT EXISTS (SELECT 1 FROM abuse_suspensions s WHERE s.user_id = account_deletions.user_id) ORDER BY user_id`
	recordOwedLinkSQL = `UPDATE account_deletions SET cancel_hash = $2, link_owed = false, due_at = LEAST(GREATEST(due_at, $3), requested_at + make_interval(secs => $4)) WHERE user_id = $1 AND status = 'pending' AND requested_by = 'self' AND NOT delete_now AND link_owed AND NOT EXISTS (SELECT 1 FROM abuse_suspensions s WHERE s.user_id = account_deletions.user_id)`
)

func (s *PostgresStore) OwedCancelLinks(ctx context.Context) ([]OwedLink, error) {
	rows, err := s.db.QueryContext(ctx, owedLinksSQL)
	if err != nil {
		return nil, fmt.Errorf("list owed cancel links: %w", err)
	}
	defer rows.Close()
	var owed []OwedLink
	for rows.Next() {
		var link OwedLink
		if err := rows.Scan(&link.UserID, &link.Email, &link.RequestedAt); err != nil {
			return nil, err
		}
		owed = append(owed, link)
	}
	return owed, rows.Err()
}

// RecordCancelLink keeps the sent link and starts its wait; recorded is false when the deletion no longer owes one.
func (s *PostgresStore) RecordCancelLink(ctx context.Context, userID, cancelHash string, dueAt time.Time) (bool, error) {
	result, err := s.db.ExecContext(ctx, recordOwedLinkSQL, userID, cancelHash, dueAt, PersonalDataDeadline.Seconds())
	if err != nil {
		return false, fmt.Errorf("record a cancel link: %w", err)
	}
	n, err := result.RowsAffected()
	return n == 1, err
}
