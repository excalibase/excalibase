package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/excalibase/provisioning-poc/internal/iam"
)

// Attachments lists what one person is attached to in one org: the mirror of
// their role and anything attached on top. It reads the tables only; a person
// with no row has none.
func (s *Store) Attachments(ctx context.Context, orgID, userID string) ([]iam.Attachment, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT COALESCE(a.managed_policy, ''), COALESCE(a.custom_policy_id, ''),
		COALESCE(p.version, 0), COALESCE(p.has_deny, false), a.scope
		FROM iam_attachments a
		LEFT JOIN iam_policies p ON p.id = a.custom_policy_id AND p.org_id = a.org_id
		WHERE a.org_id = $1 AND a.user_id = $2
		ORDER BY a.id`, orgID, userID)
	if err != nil {
		return nil, fmt.Errorf("read attachments: %w", err)
	}
	defer rows.Close()
	var attachments []iam.Attachment
	for rows.Next() {
		var attachment iam.Attachment
		if err := rows.Scan(&attachment.Managed, &attachment.CustomID, &attachment.Version, &attachment.DenyBearing, &attachment.Scope); err != nil {
			return nil, fmt.Errorf("read attachments: %w", err)
		}
		attachments = append(attachments, attachment)
	}
	return attachments, rows.Err()
}

var errPolicyVersionGone = errors.New("policy version is not current")

// PolicyDocument is the stored document of one version of an org's policy. A
// version that has since been edited is an error, so a decision never runs on a
// document other than the one the attachment read named.
func (s *Store) PolicyDocument(ctx context.Context, orgID, policyID string, version int) ([]byte, error) {
	var document []byte
	err := s.db.QueryRowContext(ctx, `SELECT document FROM iam_policies WHERE org_id = $1 AND id = $2 AND version = $3`,
		orgID, policyID, version).Scan(&document)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, errPolicyVersionGone
	}
	if err != nil {
		return nil, fmt.Errorf("read policy document: %w", err)
	}
	return document, nil
}

var _ iam.GrantSource = (*Store)(nil)
