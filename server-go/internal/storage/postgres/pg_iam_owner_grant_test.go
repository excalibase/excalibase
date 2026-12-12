//go:build integration

package postgres

import (
	"errors"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/iam"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

func (e *iamEnv) grantOwner(actor, user string) error {
	e.t.Helper()
	tx, err := e.store.db.BeginTx(e.ctx(), nil)
	if err != nil {
		e.t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := GrantOrgOwnerInTx(e.ctx(), tx, e.change(actor, user)); err != nil {
		return err
	}
	return tx.Commit()
}

// The transfer's grant goes through the role change's owner rules and attachment write.
func TestGrantOrgOwnerInTx(t *testing.T) {
	env := newIAMEnv(t)
	admin := env.member("u-admin", domain.OrgRoleAdmin)
	dev := env.member("u-dev", domain.OrgRoleDeveloper)
	denied := env.member("u-denied", domain.OrgRoleDeveloper)
	env.mustAttach(denied, customOf(env.policy("denying", true)), iam.ScopeAll)
	stranger := env.outsider("u-stranger")

	refusals := []struct {
		name, actor, user string
		want              error
	}{
		{"not a member", env.owner, stranger, storage.ErrOrgMemberNotFound},
		{"attachments only, no member row", env.owner, denied, storage.ErrOrgMemberNotFound},
		{"an actor who is not an Owner", admin, dev, storage.ErrOwnerOnly},
	}
	for _, c := range refusals {
		if err := env.grantOwner(c.actor, c.user); !errors.Is(err, c.want) {
			t.Errorf("%s: got %v, want %v", c.name, err, c.want)
		}
	}
	if env.rowRole(dev) != domain.OrgRoleDeveloper || env.rowRole(denied) != "" {
		t.Fatal("a refused grant changed a role")
	}

	if err := env.grantOwner(env.owner, admin); err != nil {
		t.Fatal(err)
	}
	if env.rowRole(admin) != domain.OrgRoleOwner {
		t.Fatalf("role = %q, want owner", env.rowRole(admin))
	}
	wantAttachments(t, env.store, writeOrgID, admin, mirrorOf("OwnerAccess"))
	if env.rowRole(env.owner) != domain.OrgRoleOwner {
		t.Fatal("the grant changed the actor")
	}
	// Granting to an Owner again writes nothing and refuses nothing.
	if err := env.grantOwner(env.owner, admin); err != nil {
		t.Fatal(err)
	}
	var owners int
	if err := env.store.db.QueryRow(`SELECT count(*) FROM org_members WHERE org_id = $1 AND role = 'owner'`, writeOrgID).Scan(&owners); err != nil {
		t.Fatal(err)
	}
	if owners != 2 {
		t.Fatalf("owners = %d, want 2", owners)
	}
}
