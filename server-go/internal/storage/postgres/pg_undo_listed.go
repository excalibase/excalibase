package postgres

import (
	"context"
	"database/sql"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// An undo records, in its own transaction, the access changes it lists for review instead of rolling back
// (EXC-988). The review reads that record, so it stays as the undo saw it whatever is changed afterwards.
const (
	// Every access change other than a member added that the account, or a service account it keyed, made
	// between $2 and $3, recorded under the undo $4.
	recordListedSQL = `WITH RECURSIVE makers(actor) AS (SELECT $1::text UNION SELECT 'service-account:' || k.service_account_id FROM service_account_keys k JOIN makers m ON k.created_by = m.actor), changes AS (SELECT g.kind, g.org_id, COALESCE(NULLIF(u.email, ''), u.username, g.user_id) AS subject, g.granted_at AS at FROM member_grants g LEFT JOIN users u ON u.id = g.user_id WHERE g.granted_by IN (SELECT actor FROM makers) AND g.granted_at >= $2 AND g.granted_at <= $3 AND g.kind <> 'org_member' UNION ALL SELECT c.kind, c.org_id, COALESCE(p.name, s.name, c.subject_id), c.changed_at FROM access_changes_made c LEFT JOIN iam_policies p ON c.kind = 'policy_edit' AND p.id = c.subject_id LEFT JOIN service_accounts s ON c.kind <> 'policy_edit' AND s.id = c.subject_id WHERE c.changed_by IN (SELECT actor FROM makers) AND c.changed_at >= $2 AND c.changed_at <= $3) INSERT INTO undo_listed_changes (email_change_id, kind, org_id, org_name, subject, changed_at) SELECT $4, c.kind, c.org_id, COALESCE(o.name, ''), c.subject, c.at FROM changes c LEFT JOIN orgs o ON o.id = c.org_id ORDER BY c.at`
	// A member the undo kept as the last owner of their org.
	recordKeptMemberSQL = `INSERT INTO undo_listed_changes (email_change_id, kind, org_id, org_name, subject, changed_at) SELECT $1, 'member_kept', $2, COALESCE((SELECT name FROM orgs WHERE id = $2), ''), COALESCE((SELECT COALESCE(NULLIF(email, ''), username) FROM users WHERE id = $3), $3), $4`
	listedCountsSQL     = `SELECT kind, count(*) FROM undo_listed_changes WHERE email_change_id = $1 GROUP BY kind`
	listedPageSQL       = `SELECT kind, org_id, org_name, subject, changed_at FROM undo_listed_changes WHERE email_change_id = $1 ORDER BY changed_at DESC, id DESC LIMIT $2 OFFSET $3`
)

func recordKeptMember(ctx context.Context, tx *sql.Tx, changeID int64, member addedMember) error {
	_, err := tx.ExecContext(ctx, recordKeptMemberSQL, changeID, member.orgID, member.userID, member.at.UTC())
	return err
}

// recordListed records every other access change the account made from the cut-off to the undo.
func recordListed(ctx context.Context, tx *sql.Tx, scope revokeScope) error {
	_, err := tx.ExecContext(ctx, recordListedSQL, scope.userID, scope.since, scope.now, scope.changeID)
	return err
}

// listedCounts counts, by kind, every change the undo changeID recorded.
func listedCounts(ctx context.Context, db querier, changeID int64) (map[string]int, error) {
	rows, err := db.QueryContext(ctx, listedCountsSQL, changeID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	counts := map[string]int{}
	for rows.Next() {
		var kind string
		var count int
		if err := rows.Scan(&kind, &count); err != nil {
			return nil, err
		}
		counts[kind] = count
	}
	return counts, rows.Err()
}

// listedPage reads one page, newest first, of the changes the undo changeID recorded.
func listedPage(ctx context.Context, db querier, changeID int64, page domain.UndoReviewPage) ([]domain.AccessChangeListed, error) {
	rows, err := db.QueryContext(ctx, listedPageSQL, changeID, page.Limit, page.Offset)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	changes := []domain.AccessChangeListed{}
	for rows.Next() {
		var change domain.AccessChangeListed
		var at time.Time
		if err := rows.Scan(&change.Kind, &change.OrgID, &change.OrgName, &change.Subject, &at); err != nil {
			return nil, err
		}
		change.At = at.UTC()
		changes = append(changes, change)
	}
	return changes, rows.Err()
}

// total adds up counts by kind.
func total(counts map[string]int) int {
	sum := 0
	for _, count := range counts {
		sum += count
	}
	return sum
}
