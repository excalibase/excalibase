package fakestore

import (
	"context"
	"errors"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

func TestOrgsMemberChangesFollowTheRealStoreRules(t *testing.T) {
	ctx := context.Background()
	orgs := NewOrgs()
	orgs.AddMember("org", "alice", domain.OrgRoleOwner)
	orgs.AddMember("org", "carol", domain.OrgRoleOwner)
	orgs.AddMember("org", "bob", domain.OrgRoleAdmin)

	bobOnCarol := storage.MemberChange{OrgID: "org", ActorID: "bob", UserID: "carol"}
	if err := orgs.UpdateOrgMemberRole(ctx, bobOnCarol, domain.OrgRoleViewer); !errors.Is(err, storage.ErrOwnerOnly) {
		t.Fatalf("admin demotes an owner: got %v", err)
	}
	if err := orgs.RemoveOrgMember(ctx, bobOnCarol); !errors.Is(err, storage.ErrOwnerOnly) {
		t.Fatalf("admin removes an owner: got %v", err)
	}
	aliceOnCarol := storage.MemberChange{OrgID: "org", ActorID: "alice", UserID: "carol"}
	if err := orgs.UpdateOrgMemberRole(ctx, aliceOnCarol, domain.OrgRoleAdmin); err != nil {
		t.Fatalf("owner demotes an owner: %v", err)
	}
	if got := orgs.Members["org"]["carol"].Role; got != domain.OrgRoleAdmin {
		t.Fatalf("carol is %q, want admin", got)
	}
	if err := orgs.RemoveOrgMember(ctx, bobOnCarol); err != nil {
		t.Fatalf("admin removes a former owner: %v", err)
	}
	if _, still := orgs.Members["org"]["carol"]; still {
		t.Fatal("carol is still a member")
	}
	aliceLeaves := storage.MemberChange{OrgID: "org", ActorID: "alice", UserID: "alice"}
	if err := orgs.RemoveOrgMember(ctx, aliceLeaves); !errors.Is(err, storage.ErrLastOwner) {
		t.Fatalf("last owner leaves: got %v", err)
	}
	ghost := storage.MemberChange{OrgID: "org", ActorID: "alice", UserID: "ghost"}
	if err := orgs.RemoveOrgMember(ctx, ghost); !errors.Is(err, storage.ErrOrgMemberNotFound) {
		t.Fatalf("unknown member: got %v", err)
	}
}
