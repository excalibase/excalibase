package postgres

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/lib/pq"

	"github.com/excalibase/provisioning-poc/internal/iam"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

var _ storage.IAMStore = (*Store)(nil)

const policyIDPrefix = "pol-"

const (
	lockOrgForPolicySQL = `SELECT owner_id FROM orgs WHERE id = $1 FOR NO KEY UPDATE`
	// holdOwnersOrgSQL, as strong as the line above.
	holdOwnersOrgForPolicySQL = `SELECT 1 FROM orgs WHERE id = $1 AND owner_id = $2 FOR NO KEY UPDATE`
	countPoliciesSQL          = `SELECT count(*) FROM iam_policies WHERE org_id = $1`
	insertPolicySQL           = `INSERT INTO iam_policies (id, org_id, name, document, has_deny, created_by)
		VALUES ($1, $2, $3, $4, $5, NULLIF($6, ''))`
	// FOR UPDATE, not NO KEY UPDATE: an attach share-locks the policy, so an edit waits for it and sees who holds the policy.
	lockPolicyForEditSQL = `SELECT version, has_deny, document FROM iam_policies WHERE id = $1 AND org_id = $2 FOR UPDATE`
	updatePolicySQL      = `UPDATE iam_policies SET document = $1, version = version + 1, updated_at = now()
		WHERE id = $2 AND org_id = $3`
	getPolicySQL = `SELECT id, org_id, name, document, version, has_deny, COALESCE(created_by, ''), created_at, updated_at
		FROM iam_policies WHERE id = $1 AND org_id = $2`
	lockPolicyForDeleteSQL = `SELECT 1 FROM iam_policies WHERE id = $1 AND org_id = $2 FOR UPDATE`
	policyIsAttachedSQL    = `SELECT EXISTS (SELECT 1 FROM iam_attachments WHERE custom_policy_id = $1 AND org_id = $2)
		OR EXISTS (SELECT 1 FROM iam_service_account_attachments WHERE custom_policy_id = $1 AND org_id = $2)`
	deletePolicySQL = `DELETE FROM iam_policies WHERE id = $1 AND org_id = $2`
	listPoliciesSQL = `SELECT id, org_id, name, document, version, has_deny, COALESCE(created_by, ''), created_at, updated_at
		FROM iam_policies WHERE org_id = $1 ORDER BY name`
)

// CreatePolicy stores a custom policy at version 1. The org row is locked so two creates cannot both
// take the last of the org's slots.
func (s *Store) CreatePolicy(ctx context.Context, draft storage.PolicyDraft) (*storage.IAMPolicy, error) {
	name := strings.TrimSpace(draft.Name)
	if name == "" || utf8.RuneCountInString(name) > storage.MaxPolicyNameLength {
		return nil, storage.ErrPolicyNameInvalid
	}
	id, err := newPolicyID()
	if err != nil {
		return nil, err
	}
	compiled, encoded, err := compileDraft(id, 1, draft.Document)
	if err != nil {
		return nil, err
	}
	var created *storage.IAMPolicy
	err = s.inTx(ctx, func(tx *sql.Tx) error {
		locked, err := lockForChange(ctx, tx, changeScope{orgID: draft.OrgID, actorID: draft.CreatedBy, orgLockSQL: lockOrgForPolicySQL})
		if err != nil {
			return err
		}
		if err := refusePolicyWrite(locked.actor, compiled.ReachesOwner()); err != nil {
			return err
		}
		if err := locked.actor.refuseBeyond(compiled, iam.ScopeAll, ""); err != nil {
			return err
		}
		var held int
		if err := tx.QueryRowContext(ctx, countPoliciesSQL, draft.OrgID).Scan(&held); err != nil {
			return fmt.Errorf("count policies: %w", err)
		}
		if held >= storage.MaxPoliciesPerOrg {
			return storage.ErrPolicyLimitReached
		}
		if _, err := tx.ExecContext(ctx, insertPolicySQL,
			id, draft.OrgID, name, encoded, compiled.DenyBearing(), draft.CreatedBy); err != nil {
			return err
		}
		created, err = scanPolicy(tx.QueryRowContext(ctx, getPolicySQL, id, draft.OrgID))
		return err
	})
	if isUniqueViolation(err) {
		return nil, storage.ErrPolicyNameTaken
	}
	return created, err
}

// refusePolicyWrite is the rule for every policy write: the actor holds the right as of now, and owner-level
// reach is for an Owner.
func refusePolicyWrite(actor actorState, reachesOwner bool) error {
	switch {
	case !actor.mayWritePolicies():
		return storage.ErrActorNotAllowed
	case reachesOwner && !actor.isOwner():
		return storage.ErrOwnerOnly
	}
	return nil
}

// DeletePolicy refuses a policy someone still holds. The row is locked first, and every attach takes a
// share lock on it before it writes, so an attach cannot slip in between the check and the delete.
func (s *Store) DeletePolicy(ctx context.Context, change storage.PolicyChange) error {
	orgID, policyID := change.OrgID, change.PolicyID
	return s.inTx(ctx, func(tx *sql.Tx) error {
		locked, err := lockForChange(ctx, tx, changeScope{orgID: orgID, actorID: change.ActorID, orgLockSQL: lockOrgSQL})
		if err != nil {
			return err
		}
		if !locked.actor.mayWritePolicies() {
			return storage.ErrActorNotAllowed
		}
		var present int
		err = tx.QueryRowContext(ctx, lockPolicyForDeleteSQL, policyID, orgID).Scan(&present)
		if errors.Is(err, sql.ErrNoRows) {
			return storage.ErrPolicyNotFound
		}
		if err != nil {
			return err
		}
		var attached bool
		if err := tx.QueryRowContext(ctx, policyIsAttachedSQL, policyID, orgID).Scan(&attached); err != nil {
			return err
		}
		if attached {
			return storage.ErrPolicyAttached
		}
		if err := refuseKeyPolicyInUse(ctx, tx, policyID, orgID); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, deletePolicySQL, policyID, orgID)
		return err
	})
}

// ListPolicies returns the org's custom policies by name.
func (s *Store) ListPolicies(ctx context.Context, orgID string) ([]*storage.IAMPolicy, error) {
	rows, err := s.db.QueryContext(ctx, listPoliciesSQL, orgID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var policies []*storage.IAMPolicy
	for rows.Next() {
		policy, err := scanPolicy(rows)
		if err != nil {
			return nil, err
		}
		policies = append(policies, policy)
	}
	return policies, rows.Err()
}

// compileDraft is the engine's verdict on a document and its canonical JSON. The engine's own error is
// kept so a caller can say which statement is wrong.
func compileDraft(id string, version int, raw []byte) (*iam.Policy, []byte, error) {
	doc, err := iam.ParseDocument(raw)
	if err != nil {
		return nil, nil, err
	}
	compiled, err := iam.Compile(id, version, doc)
	if err != nil {
		return nil, nil, err
	}
	encoded, err := doc.Encode()
	if err != nil {
		return nil, nil, err
	}
	return compiled, encoded, nil
}

func scanPolicy(row rowScanner) (*storage.IAMPolicy, error) {
	policy := &storage.IAMPolicy{}
	err := row.Scan(&policy.ID, &policy.OrgID, &policy.Name, &policy.Document, &policy.Version,
		&policy.DenyBearing, &policy.CreatedBy, &policy.CreatedAt, &policy.UpdatedAt)
	if err != nil {
		return nil, err
	}
	return policy, nil
}

func newPolicyID() (string, error) {
	raw := make([]byte, 12)
	if _, err := rand.Read(raw); err != nil {
		return "", fmt.Errorf("make a policy id: %w", err)
	}
	return policyIDPrefix + hex.EncodeToString(raw), nil
}

func isUniqueViolation(err error) bool {
	var pqErr *pq.Error
	return errors.As(err, &pqErr) && string(pqErr.Code) == uniqueViolation
}

// inTx runs fn in one transaction and commits when it returns nil.
func (s *Store) inTx(ctx context.Context, fn func(*sql.Tx) error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}

const (
	policyHolderUsersSQL = `SELECT a.user_id, COALESCE(u.username, ''), COALESCE(u.email, ''), a.scope FROM iam_attachments a
		JOIN users u ON u.id = a.user_id
		WHERE a.org_id = $1 AND COALESCE(a.managed_policy, a.custom_policy_id) = $2 ORDER BY a.user_id, a.scope`
	policyHolderAccountsSQL = `SELECT a.service_account_id, s.name, a.scope FROM iam_service_account_attachments a
		JOIN service_accounts s ON s.id = a.service_account_id AND s.org_id = a.org_id
		WHERE a.org_id = $1 AND COALESCE(a.managed_policy, a.custom_policy_id) = $2 ORDER BY a.service_account_id, a.scope`
)

// GetPolicy returns one custom policy of the org.
func (s *Store) GetPolicy(ctx context.Context, orgID, policyID string) (*storage.IAMPolicy, error) {
	policy, err := scanPolicy(s.db.QueryRowContext(ctx, getPolicySQL, policyID, orgID))
	return policy, notFoundAs(err, storage.ErrPolicyNotFound)
}

// PolicyHolders lists who holds a policy: people, then service accounts. A role's mirror row counts as holding the
// built-in policy of that role.
func (s *Store) PolicyHolders(ctx context.Context, orgID string, ref storage.PolicyRef) ([]*storage.PolicyHolder, error) {
	name := ref.Managed
	if name == "" {
		name = ref.CustomID
	}
	users, err := s.holders(ctx, policyHolderUsersSQL, orgID, name, storage.HolderUser)
	if err != nil {
		return nil, err
	}
	accounts, err := s.holders(ctx, policyHolderAccountsSQL, orgID, name, storage.HolderServiceAccount)
	return append(users, accounts...), err
}

func (s *Store) holders(ctx context.Context, query, orgID, policy, kind string) ([]*storage.PolicyHolder, error) {
	rows, err := s.db.QueryContext(ctx, query, orgID, policy)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var found []*storage.PolicyHolder
	for rows.Next() {
		holder := &storage.PolicyHolder{Kind: kind}
		dest := []any{&holder.ID, &holder.Name, &holder.Scope}
		if kind == storage.HolderUser {
			dest = []any{&holder.ID, &holder.Name, &holder.Email, &holder.Scope}
		}
		if err := rows.Scan(dest...); err != nil {
			return nil, err
		}
		found = append(found, holder)
	}
	return found, rows.Err()
}
