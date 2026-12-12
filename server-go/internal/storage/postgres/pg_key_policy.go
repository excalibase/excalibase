package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/lib/pq"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/iam"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

const (
	// accessTokensPolicyFK is the foreign key that ties a key to its policy (migration 000189).
	accessTokensPolicyFK = "access_tokens_policy_fk"
	// accessTokensPolicyMember refuses a key with a policy whose owner is not in that org (migration 000189).
	accessTokensPolicyMember = "access_tokens_policy_member"
	// memberLockSpace is the per-(org, user) advisory lock every membership write takes (migrations 000178, 000189).
	memberLockSpace = 1767992688
)

const (
	// A person is in the org when they hold an attachment there (EXC-444 Option A).
	keyPolicyOrgSQL = `SELECT p.org_id FROM iam_policies p
		WHERE p.id = $1 AND EXISTS (SELECT 1 FROM iam_attachments a WHERE a.org_id = p.org_id AND a.user_id = $2)`
	lockMemberSQL      = `SELECT pg_advisory_xact_lock($1, hashtext($2))`
	keyPolicySQL       = `SELECT version, has_deny FROM iam_policies WHERE id = $1 AND org_id = $2`
	keysUsingPolicySQL = `SELECT key_id FROM access_tokens
		WHERE policy_ref = $1 AND policy_org_id = $2 AND status = 'active' AND (expires_at IS NULL OR expires_at > now())
		ORDER BY key_id`
)

var _ storage.KeyPolicyResolver = (*Store)(nil)
var _ iam.KeyPolicySource = (*Store)(nil)

// KeyPolicyOrg implements storage.KeyPolicyResolver. A managed policy has no row, so it is not found either.
func (s *Store) KeyPolicyOrg(ctx context.Context, policyID, userID string) (string, error) {
	var orgID string
	err := s.db.QueryRowContext(ctx, keyPolicyOrgSQL, policyID, userID).Scan(&orgID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", storage.ErrPolicyNotFound
	}
	if err != nil {
		return "", fmt.Errorf("read key policy org: %w", err)
	}
	return orgID, nil
}

// KeyPolicy implements iam.KeyPolicySource.
func (s *Store) KeyPolicy(ctx context.Context, orgID, policyID string) (iam.Attachment, error) {
	attachment := iam.Attachment{CustomID: policyID, Scope: iam.ScopeAll}
	err := s.db.QueryRowContext(ctx, keyPolicySQL, policyID, orgID).Scan(&attachment.Version, &attachment.DenyBearing)
	if errors.Is(err, sql.ErrNoRows) {
		return iam.Attachment{}, storage.ErrPolicyNotFound
	}
	if err != nil {
		return iam.Attachment{}, fmt.Errorf("read key policy: %w", err)
	}
	return attachment, nil
}

// refuseKeyPolicyInUse names the active keys that carry the policy. It runs after the policy row is locked FOR
// UPDATE, and a new key's foreign key check share-locks that row, so no key can appear between it and the delete.
func refuseKeyPolicyInUse(ctx context.Context, tx *sql.Tx, policyID, orgID string) error {
	rows, err := tx.QueryContext(ctx, keysUsingPolicySQL, policyID, orgID)
	if err != nil {
		return errReadingKeys(err)
	}
	defer rows.Close()
	var keyIDs []string
	for rows.Next() {
		var keyID string
		if err := rows.Scan(&keyID); err != nil {
			return errReadingKeys(err)
		}
		keyIDs = append(keyIDs, keyID)
	}
	if err := rows.Err(); err != nil {
		return errReadingKeys(err)
	}
	if len(keyIDs) > 0 {
		return &storage.PolicyKeysError{KeyIDs: keyIDs}
	}
	return nil
}

func errReadingKeys(err error) error { return fmt.Errorf("read keys using the policy: %w", err) }

// isKeyPolicyViolation is an insert whose policy is not a row of its org (unknown, managed, or deleted meanwhile), or
// whose owner is no longer in that org.
func isKeyPolicyViolation(err error) bool {
	var violated *pq.Error
	return errors.As(err, &violated) && violated.Code == foreignKeyViolation &&
		(violated.Constraint == accessTokensPolicyFK || violated.Constraint == accessTokensPolicyMember)
}

// lockKeyPolicyMember takes the lock a leave of the key's org takes, before any row lock, so a rotation and a leave
// queue on it in one order. The insert's own check takes it again; a key with no policy takes nothing.
func lockKeyPolicyMember(ctx context.Context, tx *sql.Tx, key *domain.AccessToken) error {
	if key.PolicyOrgID == "" {
		return nil
	}
	if _, err := tx.ExecContext(ctx, lockMemberSQL, memberLockSpace, key.PolicyOrgID+"/"+key.UserID); err != nil {
		return fmt.Errorf("lock the key owner's membership: %w", err)
	}
	return nil
}
