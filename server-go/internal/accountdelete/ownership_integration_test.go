//go:build integration

package accountdelete_test

import (
	"context"
	"errors"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/accountdelete"
)

func TestPostgres_TransferOwnership(t *testing.T) {
	w := newWorld(t)
	w.user(alice, "user")
	w.user(bob, "user")
	w.user(carol, "user")
	w.org(orgTeam, alice, map[string]string{bob: ownerRole, carol: "admin"})
	ctx := context.Background()

	refusals := []struct {
		name     string
		from, to string
		org      string
		want     error
	}{
		{"not the accountable owner", bob, alice, orgTeam, accountdelete.ErrNotAccountableOwner},
		{"target holds no owner row", alice, carol, orgTeam, accountdelete.ErrTargetNotOwner},
		{"target is not a member", alice, "u-nobody", orgTeam, accountdelete.ErrTargetNotOwner},
		{"target is the caller", alice, alice, orgTeam, accountdelete.ErrTargetNotOwner},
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

	w.exec(`UPDATE users SET active = false WHERE id = 'u-bob'`)
	if _, err := w.store.TransferOwnership(ctx, orgTeam, alice, bob); !errors.Is(err, accountdelete.ErrTargetNotOwner) {
		t.Fatalf("to a switched-off account: %v", err)
	}
	w.exec(`UPDATE users SET active = true WHERE id = 'u-bob'`)

	moved, err := w.store.TransferOwnership(ctx, orgTeam, alice, bob)
	if err != nil {
		t.Fatal(err)
	}
	if moved.OrgName != orgTeam || moved.FromEmail != alice+"@example.test" || moved.ToEmail != bob+"@example.test" {
		t.Fatalf("moved %+v", moved)
	}
	if w.count(`SELECT count(*) FROM orgs WHERE id = 'org-team' AND owner_id = 'u-bob'`) != 1 {
		t.Fatal("the org did not move")
	}
	// Once handed over, the org no longer blocks alice's own deletion.
	holdings, err := w.store.DeletionHoldings(ctx, alice)
	if err != nil || len(holdings.Orgs) != 0 {
		t.Fatalf("alice still owns %+v %v", holdings, err)
	}
}
