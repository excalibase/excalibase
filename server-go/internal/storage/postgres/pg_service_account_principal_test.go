//go:build integration

package postgres

import (
	"context"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/credgen"
	"github.com/excalibase/provisioning-poc/internal/domain"
)

// A service account has no users row, so nothing keyed on a user can ever name it: not an org's owner, not a
// member, not the holder of a token, not a sign-in.
func TestServiceAccountCannotBeAccountableOwner(t *testing.T) {
	store, owner := setupOrgTest(t)
	ctx := credgen.Unchecked(context.Background())
	seedOrgWithOwner(t, store, "org-sa-owner", owner)
	accountID := seedServiceAccount(t, store, "org-sa-owner", "deploy-bot")

	if err := store.CreateOrgWithOwner(ctx, ownedOrg("org-sa-owned", "org-sa-owned", accountID, domain.Free), 0); err == nil {
		t.Fatal("an org was created with a service account as its owner")
	}
	if org, _ := store.FindOrgByID(ctx, "org-sa-owned"); org != nil {
		t.Fatal("the refused org was left behind")
	}
	if err := store.AddOrgMember(ctx, &domain.OrgMember{OrgID: "org-sa-owner", UserID: accountID, Role: domain.OrgRoleOwner, AddedBy: accountID}); err == nil {
		t.Fatal("a service account became an org member")
	}
	if member, _ := store.GetOrgMember(ctx, "org-sa-owner", accountID); member != nil {
		t.Fatalf("membership row exists: %+v", member)
	}
	if user, _ := store.FindUserByID(ctx, accountID); user != nil {
		t.Fatalf("a service account has a user row: %+v", user)
	}
	token := &domain.AccessToken{TokenHash: "hash-of-a-minted-key", TokenPrefix: "excb_", UserID: accountID, Name: "self-minted"}
	if err := store.CreateToken(ctx, token); err == nil {
		t.Fatal("a service account holds a personal access token")
	}
}
