package postgres

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/excalibase/provisioning-poc/internal/authz"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/iam"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

const orgResource = "org"

// attachmentRow is one stored attachment with its compiled policy.
type attachmentRow struct {
	source string
	key    grantKey
	denies bool
	policy *iam.Policy
}

// actorState is the acting person as of now, read under the locks of the change: the role of their member
// row, if any, and every attachment they hold.
type actorState struct {
	rowRole string
	grants  []iam.Grant
	denies  bool
}

func loadActor(ctx context.Context, tx *sql.Tx, orgID, actorID, rowRole string) (actorState, error) {
	state := actorState{rowRole: rowRole}
	rows, err := loadAttachmentRows(ctx, tx, orgID, actorID)
	if err != nil {
		return state, err
	}
	for _, row := range rows {
		state.grants = append(state.grants, iam.Grant{Policy: row.policy, Scope: row.key.scope})
		state.denies = state.denies || row.denies
	}
	return state, nil
}

// may asks the real engine whether the actor's attachments allow the action on the org.
func (a actorState) may(action authz.Action) bool {
	return iam.Decide(a.grants, action, orgResource).Allowed
}

// mayWritePolicies is the right to write policies, and no deny anywhere: a person who holds a deny may not touch
// a policy at all, so they cannot edit away the deny that applies to them.
func (a actorState) mayWritePolicies() bool {
	return a.may(authz.IAMWritePolicy) && !a.denies
}

func (a actorState) isOwner() bool { return a.rowRole == domain.OrgRoleOwner }

// refuseBeyond is the rule that nobody hands out more than they hold: everything the policy allows, at the scope
// it is given, must be covered by what the actor holds and not overlap a deny that applies to them. An Owner holds
// every grantable action. The policy named in except is left out of what the actor holds, so an edit cannot use the
// policy being edited to vouch for itself.
func (a actorState) refuseBeyond(given *iam.Policy, scope, except string) error {
	if a.isOwner() {
		return nil
	}
	held := make([]iam.Grant, 0, len(a.grants))
	for _, grant := range a.grants {
		if grant.Policy == nil || grant.Policy.ID() != except {
			held = append(held, grant)
		}
	}
	if err := iam.Contains(held, iam.Grant{Policy: given, Scope: scope}); err != nil {
		return fmt.Errorf("%w: %v", storage.ErrBeyondActor, err)
	}
	return nil
}

// loadAttachmentRows reads one person's attachments, mirror rows included, each with its compiled policy.
func loadAttachmentRows(ctx context.Context, tx *sql.Tx, orgID, userID string) ([]attachmentRow, error) {
	return queryAttachmentRows(ctx, tx, loadAttachmentsSQL, orgID, userID)
}

// queryAttachmentRows runs a query that selects source, managed policy, custom policy, scope, deny flag, version
// and document of one principal's attachments.
func queryAttachmentRows(ctx context.Context, tx *sql.Tx, query, orgID, principalID string) ([]attachmentRow, error) {
	rows, err := tx.QueryContext(ctx, query, orgID, principalID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var loaded []attachmentRow
	for rows.Next() {
		var row attachmentRow
		var version int
		var document string
		if err := rows.Scan(&row.source, &row.key.managed, &row.key.custom, &row.key.scope, &row.denies, &version, &document); err != nil {
			return nil, err
		}
		if row.policy, err = policyOfRow(row.key, version, document); err != nil {
			return nil, err
		}
		loaded = append(loaded, row)
	}
	return loaded, rows.Err()
}

func policyOfRow(key grantKey, version int, document string) (*iam.Policy, error) {
	if key.managed != "" {
		policy, _ := iam.ManagedForRole(roleOfManaged(key.managed))
		return policy, nil
	}
	return compileStored(key.custom, version, []byte(document))
}

func compileStored(id string, version int, document []byte) (*iam.Policy, error) {
	parsed, err := iam.ParseDocument(document)
	if err != nil {
		return nil, fmt.Errorf("stored policy %s: %w", id, err)
	}
	return iam.Compile(id, version, parsed)
}

// reachesOwner is whether what a person holds hands them owner-level power: the Owner role, managed
// OwnerAccess at any scope, or a custom policy whose allows name an owner-only action. A policy that
// cannot be found counts as reaching it.
func reachesOwner(a access, policies map[string]*iam.Policy) bool {
	if a.role == domain.OrgRoleOwner {
		return true
	}
	for key := range a.grants {
		if key.managed != "" {
			policy, _ := iam.ManagedForRole(roleOfManaged(key.managed))
			if policy == nil || policy.ReachesOwner() {
				return true
			}
		} else if policy := policies[key.custom]; policy == nil || policy.ReachesOwner() {
			return true
		}
	}
	return false
}
