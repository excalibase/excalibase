package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/excalibase/provisioning-poc/internal/iam"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

var _ iam.ServiceAccountGrantSource = (*Store)(nil)

const (
	accountExistsSQL = `SELECT 1 FROM service_accounts WHERE id = $1 AND org_id = $2`
	// An account that is disabled, deleted or of another org has no row here, so it has no grants.
	accountAttachmentsSQL = `SELECT COALESCE(a.managed_policy, ''), COALESCE(a.custom_policy_id, ''),
		COALESCE(p.version, 0), COALESCE(p.has_deny, false), a.scope, a.created_at
	FROM iam_service_account_attachments a
	JOIN service_accounts s ON s.id = a.service_account_id AND s.org_id = a.org_id
	LEFT JOIN iam_policies p ON p.id = a.custom_policy_id AND p.org_id = a.org_id
	WHERE a.org_id = $1 AND a.service_account_id = $2 AND s.disabled_at IS NULL
	ORDER BY a.id`
	accountPoliciesSQL = `SELECT COALESCE(a.managed_policy, ''), COALESCE(a.custom_policy_id, ''),
		COALESCE(p.version, 0), COALESCE(p.has_deny, false), a.scope, a.created_at
	FROM iam_service_account_attachments a
	LEFT JOIN iam_policies p ON p.id = a.custom_policy_id AND p.org_id = a.org_id
	WHERE a.org_id = $1 AND a.service_account_id = $2
	ORDER BY a.id`
)

// ServiceAccountAttachments lists what an account is attached to: none for an account that is disabled,
// deleted or in another org. It reads the tables only.
func (s *Store) ServiceAccountAttachments(ctx context.Context, orgID, accountID string) ([]iam.Attachment, error) {
	held, err := s.readAccountPolicies(ctx, accountAttachmentsSQL, orgID, accountID)
	if err != nil {
		return nil, err
	}
	attachments := make([]iam.Attachment, 0, len(held))
	for _, one := range held {
		attachments = append(attachments, iam.Attachment{Managed: one.Policy.Managed, CustomID: one.Policy.CustomID,
			Version: one.Version, DenyBearing: one.DenyBearing, Scope: one.Scope})
	}
	return attachments, nil
}

// ListServiceAccountPolicies: see storage.ServiceAccountPolicyStore. A disabled account is listed with what
// it holds; one that is gone or of another org is not found.
func (s *Store) ListServiceAccountPolicies(ctx context.Context, orgID, accountID string) ([]storage.ServiceAccountPolicy, error) {
	var present int
	if err := s.db.QueryRowContext(ctx, accountExistsSQL, accountID, orgID).Scan(&present); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, storage.ErrServiceAccountNotFound
		}
		return nil, err
	}
	return s.readAccountPolicies(ctx, accountPoliciesSQL, orgID, accountID)
}

func (s *Store) readAccountPolicies(ctx context.Context, query, orgID, accountID string) ([]storage.ServiceAccountPolicy, error) {
	rows, err := s.db.QueryContext(ctx, query, orgID, accountID)
	if err != nil {
		return nil, fmt.Errorf("read service account attachments: %w", err)
	}
	defer rows.Close()
	var held []storage.ServiceAccountPolicy
	for rows.Next() {
		var one storage.ServiceAccountPolicy
		if err := rows.Scan(&one.Policy.Managed, &one.Policy.CustomID, &one.Version, &one.DenyBearing, &one.Scope, &one.CreatedAt); err != nil {
			return nil, fmt.Errorf("read service account attachments: %w", err)
		}
		held = append(held, one)
	}
	return held, rows.Err()
}
