//go:build integration

package accountdelete_test

import (
	"context"
	"errors"
	"github.com/excalibase/provisioning-poc/internal/credgen"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/accountdelete"
)

const (
	dave     = "u-dave"
	erin     = "u-erin"
	frank    = "u-frank"
	svcBot   = "u-bot"
	orgOther = "org-other"
)

// transferWorld is org-team, owned by alice, with one member of each kind a transfer must judge, and
// org-other, whose only member is frank.
func transferWorld(t *testing.T) *world {
	t.Helper()
	w := newWorld(t)
	for _, id := range []string{alice, bob, carol, dave, erin, frank, svcBot} {
		w.user(id, "user")
	}
	w.org(orgTeam, alice, map[string]string{bob: ownerRole, carol: "admin", erin: "developer", svcBot: "admin"})
	w.org(orgOther, frank, nil)
	w.exec(`INSERT INTO pending_invites (org_id, email, role, invited_by, token_hash, expires_at) VALUES ($1, $2, 'admin', $3, 'invite-hash', now() + interval '1 day')`, orgTeam, dave+"@example.test", alice)
	w.exec(`INSERT INTO abuse_suspensions (user_id, email, reason) VALUES ($1, $2, 'abuse')`, erin, erin+"@example.test")
	w.exec(`UPDATE users SET kind = 'service' WHERE id = $1`, svcBot)
	return w
}

func TestPostgres_TransferOwnershipRefusals(t *testing.T) {
	w := transferWorld(t)
	ctx := credgen.Unchecked(context.Background())

	refusals := []struct {
		name     string
		from, to string
		org      string
		want     error
	}{
		{"not the accountable owner", bob, alice, orgTeam, accountdelete.ErrNotAccountableOwner},
		{"target is not a member", alice, "u-nobody", orgTeam, accountdelete.ErrTargetNotEligible},
		{"target only has a pending invite", alice, dave, orgTeam, accountdelete.ErrTargetNotEligible},
		{"target is a member of another org", alice, frank, orgTeam, accountdelete.ErrTargetNotEligible},
		{"target is suspended", alice, erin, orgTeam, accountdelete.ErrTargetNotEligible},
		{"target is a service account", alice, svcBot, orgTeam, accountdelete.ErrTargetNotEligible},
		{"target is the caller", alice, alice, orgTeam, accountdelete.ErrTargetNotEligible},
		{"no such org", alice, bob, "org-none", accountdelete.ErrOrgNotFound},
	}
	for _, c := range refusals {
		if _, err := w.store.TransferOwnership(ctx, c.org, c.from, c.to); !errors.Is(err, c.want) {
			t.Errorf("%s: got %v, want %v", c.name, err, c.want)
		}
	}
	if w.count(`SELECT count(*) FROM orgs WHERE id = 'org-team' AND owner_id = 'u-alice'`) != 1 {
		t.Fatal("a refused transfer moved the org")
	}
	if w.count(`SELECT count(*) FROM org_members WHERE org_id = 'org-team' AND role = 'owner'`) != 2 {
		t.Fatal("a refused transfer granted Owner")
	}
}

// A shared org must be handed to a member the owner picks, and Studio grants no Owner role, so the
// transfer takes any active member and makes them Owner itself.
func TestPostgres_TransferOwnershipMakesAMemberOwner(t *testing.T) {
	w := transferWorld(t)
	ctx := credgen.Unchecked(context.Background())
	w.exec(`UPDATE users SET active = false WHERE id = 'u-carol'`)
	if _, err := w.store.TransferOwnership(ctx, orgTeam, alice, carol); !errors.Is(err, accountdelete.ErrTargetNotEligible) {
		t.Fatalf("to a switched-off account: %v", err)
	}
	w.exec(`UPDATE users SET active = true WHERE id = 'u-carol'`)

	moved, err := w.store.TransferOwnership(ctx, orgTeam, alice, carol)
	if err != nil {
		t.Fatal(err)
	}
	if moved.OrgName != orgTeam || moved.FromEmail != alice+"@example.test" || moved.ToEmail != carol+"@example.test" {
		t.Fatalf("moved %+v", moved)
	}
	if w.count(`SELECT count(*) FROM orgs WHERE id = 'org-team' AND owner_id = 'u-carol'`) != 1 {
		t.Fatal("the org did not move")
	}
	if w.count(`SELECT count(*) FROM org_members WHERE org_id = 'org-team' AND user_id = 'u-carol' AND role = 'owner'`) != 1 {
		t.Fatal("the new accountable owner was not made Owner")
	}
	if w.count(`SELECT count(*) FROM iam_attachments WHERE org_id = 'org-team' AND user_id = 'u-carol' AND managed_policy = 'OwnerAccess'`) != 1 ||
		w.count(`SELECT count(*) FROM iam_attachments WHERE org_id = 'org-team' AND user_id = 'u-carol' AND managed_policy = 'AdminAccess'`) != 0 {
		t.Fatal("the new owner's policy attachments do not match the Owner role")
	}
	// The old owner keeps their role until their own deletion removes them.
	if w.count(`SELECT count(*) FROM org_members WHERE org_id = 'org-team' AND user_id = 'u-alice' AND role = 'owner'`) != 1 {
		t.Fatal("the transfer demoted the old owner")
	}
	holdings, err := w.store.DeletionHoldings(ctx, alice)
	if err != nil || len(holdings.Orgs) != 0 {
		t.Fatalf("alice still owns %+v %v", holdings, err)
	}
}

// Handing to someone who is already an Owner still works and changes no role.
func TestPostgres_TransferOwnershipToAnOwner(t *testing.T) {
	w := newWorld(t)
	w.user(alice, "user")
	w.user(bob, "user")
	w.org(orgTeam, alice, map[string]string{bob: ownerRole})
	if _, err := w.store.TransferOwnership(credgen.Unchecked(context.Background()), orgTeam, alice, bob); err != nil {
		t.Fatal(err)
	}
	if w.count(`SELECT count(*) FROM orgs WHERE id = 'org-team' AND owner_id = 'u-bob'`) != 1 ||
		w.count(`SELECT count(*) FROM org_members WHERE org_id = 'org-team' AND role = 'owner'`) != 2 {
		t.Fatal("transfer to an existing Owner")
	}
}
