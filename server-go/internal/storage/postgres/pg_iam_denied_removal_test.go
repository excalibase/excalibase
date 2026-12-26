//go:build integration

package postgres

import (
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/iam"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// Removing a person takes their denies away, so it takes the right that detaching one takes.
func TestRemovingSomeoneWithADenyTakesAnOwner(t *testing.T) {
	env := newIAMEnv(t)
	admin := env.member("u-admin", domain.OrgRoleAdmin)
	denied := env.member("u-denied", domain.OrgRoleDeveloper)
	env.mustAttach(denied, customOf(env.policy("denier", true)), projectScope)

	wantRefusal(t, "removal by an admin", env.store.RemovePrincipal(env.ctx(), env.change(admin, denied)), storage.ErrDeniedRemoval)
	if err := env.store.RemovePrincipal(env.ctx(), env.change(env.owner, denied)); err != nil {
		t.Fatalf("removal by an owner: %v", err)
	}
	wantAttachments(t, env.store, writeOrgID, denied)
}

// A member row beside a deny is not something the store writes; a removal is refused all the same.
func TestRemovingARowThatHoldsADenyTakesAnOwner(t *testing.T) {
	env := newIAMEnv(t)
	admin := env.member("u-admin", domain.OrgRoleAdmin)
	person := env.member("u-row", domain.OrgRoleDeveloper)
	if _, err := env.store.DB().Exec(`INSERT INTO iam_attachments (org_id, user_id, custom_policy_id, scope, source)
		VALUES ($1, $2, $3, $4, 'iam')`, writeOrgID, person, env.policy("denier", true), iam.ScopeAll); err != nil {
		t.Fatal(err)
	}

	wantRefusal(t, "removal by an admin", env.store.RemoveOrgMember(env.ctx(), env.change(admin, person)), storage.ErrDeniedRemoval)
	if err := env.store.RemoveOrgMember(env.ctx(), env.change(env.owner, person)); err != nil {
		t.Fatalf("removal by an owner: %v", err)
	}
	wantAttachments(t, env.store, writeOrgID, person)
}
