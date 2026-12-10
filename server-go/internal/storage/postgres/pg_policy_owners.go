package postgres

import (
	"context"
	"fmt"

	"github.com/excalibase/provisioning-poc/internal/iam/membership"
)

// PolicyOwnerAddresses are the addresses of the people who hold the owner-level managed policy in the org, org-wide:
// the owner an owners mail goes to while the policies decide. A person whose owner row lost its attachment and one
// whose OwnerAccess is scoped to a project are not owners here, and neither is an inactive or unverified account,
// as for the credit audience.
func (s *Store) PolicyOwnerAddresses(ctx context.Context, orgID string) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT DISTINCT u.email
		FROM iam_attachments a JOIN users u ON u.id = a.user_id
		WHERE a.org_id = $1 AND a.managed_policy = 'OwnerAccess' AND a.scope = '*' AND u.active AND u.email_verified_at IS NOT NULL AND position('@' in u.email) > 1
		ORDER BY u.email`, orgID)
	if err != nil {
		return nil, fmt.Errorf("list the owners by policy: %w", err)
	}
	defer rows.Close()
	var addresses []string
	for rows.Next() {
		var address string
		if err := rows.Scan(&address); err != nil {
			return nil, fmt.Errorf("list the owners by policy: %w", err)
		}
		addresses = append(addresses, address)
	}
	return addresses, rows.Err()
}

var _ membership.PolicyOwnerLister = (*Store)(nil)
