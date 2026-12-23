package accountdelete

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/lib/pq"
)

// The reads of a deletion that cannot finish (EXC-1127). Every time is the database's clock, the one the purge
// reads, so a host clock that drifts neither raises nor hides an alert.
const (
	// stuckListSQL is read twice, for the held deletions and for the others, so each has its own limit. A held one is
	// the holder's own of a suspended account; one that owes its cancel link is listed at once.
	stuckListSQL = `SELECT d.user_id, COALESCE(u.email, ''), d.delete_now, d.requested_at, d.due_at, EXTRACT(EPOCH FROM now() - d.due_at), EXTRACT(EPOCH FROM now() - d.requested_at), d.stuck_notified_at IS NOT NULL, (d.requested_by = 'self' AND NOT d.delete_now AND d.cancel_hash IS NULL), EXISTS (SELECT 1 FROM abuse_suspensions s WHERE s.user_id = d.user_id) FROM account_deletions d LEFT JOIN users u ON u.id = d.user_id WHERE d.status = 'pending' AND (d.requested_by = 'self' AND NOT d.delete_now AND EXISTS (SELECT 1 FROM abuse_suspensions s WHERE s.user_id = d.user_id)) = $3 AND (d.due_at < now() - make_interval(secs => $1) OR (NOT $3 AND d.requested_by = 'self' AND NOT d.delete_now AND d.cancel_hash IS NULL)) ORDER BY d.due_at, d.user_id LIMIT $2`
	// The claim for the holder's one mail: only a delete-now that is past due by more than the wait, not yet claimed.
	claimStuckNoticeSQL   = `UPDATE account_deletions SET stuck_notified_at = now() WHERE user_id = $1 AND status = 'pending' AND delete_now AND stuck_notified_at IS NULL AND due_at < now() - make_interval(secs => $2) RETURNING (SELECT email FROM users WHERE id = $1)`
	releaseStuckNoticeSQL = `UPDATE account_deletions SET stuck_notified_at = NULL WHERE user_id = $1 AND status = 'pending'`
)

// stuckBlockersSQL is what keeps the purge from finishing, as PurgeAccount reads it: a project of an org the
// account owned alone (a database, or a container with none), an org that has other members now, a suspension of an account
// that asked itself, and a cancel link not sent yet. The five selects return the same eight columns.
const stuckBlockersSQL = `SELECT o.owner_id, 'project', d.project_id, COALESCE(d.project_name, ''), o.id, o.name, d.status, COALESCE(d.failure_reason, '') FROM database_instances d JOIN orgs o ON o.id = d.org_id WHERE o.owner_id = ANY($1) AND NOT EXISTS (SELECT 1 FROM org_members m WHERE m.org_id = o.id AND m.user_id <> o.owner_id) AND NOT EXISTS (SELECT 1 FROM project_members pm WHERE pm.org_id = o.id AND pm.user_id <> o.owner_id)
		UNION ALL
		SELECT o.owner_id, 'container', p.id, p.name, o.id, o.name, p.status, '' FROM projects p JOIN orgs o ON o.id = p.org_id WHERE o.owner_id = ANY($1) AND NOT EXISTS (SELECT 1 FROM database_instances d WHERE d.container_id = p.id) AND NOT EXISTS (SELECT 1 FROM org_members m WHERE m.org_id = o.id AND m.user_id <> o.owner_id) AND NOT EXISTS (SELECT 1 FROM project_members pm WHERE pm.org_id = o.id AND pm.user_id <> o.owner_id)
		UNION ALL
		SELECT o.owner_id, 'shared_org', '', '', o.id, o.name, '', '' FROM orgs o WHERE o.owner_id = ANY($1) AND (EXISTS (SELECT 1 FROM org_members m WHERE m.org_id = o.id AND m.user_id <> o.owner_id) OR EXISTS (SELECT 1 FROM project_members pm WHERE pm.org_id = o.id AND pm.user_id <> o.owner_id))
		UNION ALL
		SELECT d.user_id, 'cancel_link', '', '', '', '', '', '' FROM account_deletions d WHERE d.user_id = ANY($1) AND d.status = 'pending' AND d.requested_by = 'self' AND NOT d.delete_now AND d.cancel_hash IS NULL AND NOT EXISTS (SELECT 1 FROM abuse_suspensions s WHERE s.user_id = d.user_id)
		UNION ALL
		SELECT d.user_id, 'suspension', '', '', '', '', '', '' FROM account_deletions d JOIN abuse_suspensions s ON s.user_id = d.user_id WHERE d.user_id = ANY($1) AND d.requested_by = 'self' AND NOT d.delete_now
		ORDER BY 1, 5, 3`

// StuckDeletions lists the pending deletions more than after past due, oldest due first, with what blocks each.
func (s *PostgresStore) StuckDeletions(ctx context.Context, after time.Duration) ([]Stuck, error) {
	var stuck []Stuck
	for _, held := range []bool{false, true} {
		read, err := s.readStuck(ctx, after, held)
		if err != nil {
			return nil, err
		}
		stuck = append(stuck, read...)
	}
	slices.SortStableFunc(stuck, func(a, b Stuck) int { return a.DueAt.Compare(b.DueAt) })
	return s.withBlockers(ctx, stuck)
}

func (s *PostgresStore) readStuck(ctx context.Context, after time.Duration, held bool) ([]Stuck, error) {
	limit := s.stuckLimit
	if limit == 0 {
		limit = stuckListLimit
	}
	rows, err := s.db.QueryContext(ctx, stuckListSQL, after.Seconds(), limit, held)
	if err != nil {
		return nil, fmt.Errorf("list stuck deletions: %w", err)
	}
	defer rows.Close()
	var stuck []Stuck
	for rows.Next() {
		var item Stuck
		var pastDue, age float64
		if err := rows.Scan(&item.UserID, &item.Email, &item.DeleteNow, &item.RequestedAt, &item.DueAt, &pastDue, &age, &item.Notified, &item.LinkOwed, &item.Suspended); err != nil {
			return nil, err
		}
		item.PastDue, item.Age = seconds(pastDue), seconds(age)
		stuck = append(stuck, item)
	}
	return stuck, rows.Err()
}

func seconds(value float64) time.Duration { return time.Duration(value * float64(time.Second)) }

// withBlockers adds to each deletion what blocks it, read once for all of them.
func (s *PostgresStore) withBlockers(ctx context.Context, stuck []Stuck) ([]Stuck, error) {
	if len(stuck) == 0 {
		return stuck, nil
	}
	ids := make([]string, len(stuck))
	for i, item := range stuck {
		ids[i] = item.UserID
	}
	rows, err := s.db.QueryContext(ctx, stuckBlockersSQL, pq.Array(ids))
	if err != nil {
		return nil, fmt.Errorf("read what blocks the stuck deletions: %w", err)
	}
	defer rows.Close()
	byUser := map[string][]Blocker{}
	for rows.Next() {
		var owner string
		var b Blocker
		if err := rows.Scan(&owner, &b.Kind, &b.ProjectID, &b.ProjectName, &b.OrgID, &b.OrgName, &b.Status, &b.Failure); err != nil {
			return nil, err
		}
		byUser[owner] = append(byUser[owner], b)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i := range stuck {
		stuck[i].Blockers = byUser[stuck[i].UserID]
	}
	return stuck, nil
}

// ClaimStuckNotice settles the holder's mail for the one caller that finds it unsettled.
func (s *PostgresStore) ClaimStuckNotice(ctx context.Context, userID string, after time.Duration) (string, bool, error) {
	var address sql.NullString
	err := s.db.QueryRowContext(ctx, claimStuckNoticeSQL, userID, after.Seconds()).Scan(&address)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("claim the stuck notice: %w", err)
	}
	return address.String, true, nil
}

// ReleaseStuckNotice makes the mail owed again after a send that failed.
func (s *PostgresStore) ReleaseStuckNotice(ctx context.Context, userID string) error {
	if _, err := s.db.ExecContext(ctx, releaseStuckNoticeSQL, userID); err != nil {
		return fmt.Errorf("give back the stuck notice: %w", err)
	}
	return nil
}
