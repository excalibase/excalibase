package postgres

import (
	"context"

	"github.com/excalibase/provisioning-poc/internal/storage"
)

// A person with attachments and no member row is an outsider while IAM is off, yet holds access the
// moment it is on. The member list cannot show them, so this lists them.
const rowlessPrincipalsSQL = `SELECT u.id, u.email, u.username, count(*)
	FROM iam_attachments a
	JOIN users u ON u.id = a.user_id
	WHERE a.org_id = $1 AND NOT EXISTS (
		SELECT 1 FROM org_members m WHERE m.org_id = a.org_id AND m.user_id = a.user_id)
	GROUP BY u.id, u.email, u.username
	ORDER BY u.id`

// ListRowlessPrincipals: see storage.IAMStore.
func (s *Store) ListRowlessPrincipals(ctx context.Context, orgID string) ([]*storage.RowlessPrincipal, error) {
	rows, err := s.db.QueryContext(ctx, rowlessPrincipalsSQL, orgID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var people []*storage.RowlessPrincipal
	for rows.Next() {
		person := &storage.RowlessPrincipal{OrgID: orgID}
		if err := rows.Scan(&person.UserID, &person.Email, &person.Username, &person.Attachments); err != nil {
			return nil, err
		}
		people = append(people, person)
	}
	return people, rows.Err()
}
