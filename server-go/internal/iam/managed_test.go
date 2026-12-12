package iam

import (
	"sort"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/authz"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/routepolicy"
)

var ladder = []string{domain.OrgRoleViewer, domain.OrgRoleDeveloper, domain.OrgRoleAdmin, domain.OrgRoleOwner}

// noOrgRole are the actions no org role holds today. A new action has to be
// mapped to a rung or named here on purpose; it cannot slip through unmapped.
var noOrgRole = map[authz.Action]string{
	authz.ProjectEstimate:      "answered for any signed-in caller, not by a role",
	authz.ProjectList:          "a list filtered by project:Get, not gated by a role",
	authz.MonitoringListAlerts: "a list filtered by monitoring:GetAlerts, not gated by a role",
}

func pinnedWithoutRole(action authz.Action) bool {
	switch action.Service() {
	case authz.ServicePlatform, authz.ServiceSelf, authz.ServiceCatalog:
		return true
	}
	_, pinned := noOrgRole[action]
	return pinned
}

func TestManagedPoliciesReproduceTheRoleLadder(t *testing.T) {
	for _, action := range authz.All() {
		_, mapped := routepolicy.RoleFor(action)
		if !mapped && !pinnedWithoutRole(action) {
			t.Errorf("%s is in the catalogue but no org role holds it and it is not pinned in noOrgRole", action)
		}
		if mapped && pinnedWithoutRole(action) {
			t.Errorf("%s is pinned as roleless but a role holds it", action)
		}
	}
	for _, role := range ladder {
		policy, ok := ManagedForRole(role)
		if !ok {
			t.Fatalf("no managed policy for %s", role)
		}
		for _, action := range authz.All() {
			want := routepolicy.RoleHolds(role, action)
			if got := allowed(wide(policy), action, "project/prj-a"); got != want {
				t.Errorf("%s on %s: policy %v, role check %v", role, action, got, want)
			}
		}
	}
}

func TestManagedPoliciesAreTheFourRungsAndReadOnly(t *testing.T) {
	want := map[string]string{
		domain.OrgRoleViewer: "ViewerAccess", domain.OrgRoleDeveloper: "DeveloperAccess",
		domain.OrgRoleAdmin: "AdminAccess", domain.OrgRoleOwner: "OwnerAccess",
	}
	for role, id := range want {
		policy, ok := ManagedForRole(role)
		if !ok || policy.ID() != id || policy.Version() != 1 || policy.DenyBearing() || !IsManagedID(id) {
			t.Errorf("%s: %+v %v", role, policy, ok)
		}
	}
	for _, role := range []string{"", "editor", "OWNER", "platform_admin"} {
		if _, ok := ManagedForRole(role); ok {
			t.Errorf("a managed policy exists for %q", role)
		}
	}
	if IsManagedID("pol-1") || IsManagedID("") {
		t.Error("a custom id counted as managed")
	}
	if len(ManagedPolicies()) != 4 {
		t.Errorf("%d managed policies, want 4", len(ManagedPolicies()))
	}
	ManagedPolicies()[0] = nil
	if ManagedPolicies()[0] == nil {
		t.Error("the managed list can be edited by a caller")
	}
}

func TestOwnerIsAdminPlusTheOwnerOnlyActions(t *testing.T) {
	admin, _ := ManagedForRole(domain.OrgRoleAdmin)
	owner, _ := ManagedForRole(domain.OrgRoleOwner)
	var extra []string
	for _, action := range authz.All() {
		inAdmin := allowed(wide(admin), action, "org")
		inOwner := allowed(wide(owner), action, "org")
		if inAdmin && !inOwner {
			t.Errorf("an owner lacks %s that an admin holds", action)
		}
		if inOwner && !inAdmin {
			extra = append(extra, string(action))
		}
	}
	sort.Strings(extra)
	want := []string{"org:Delete", "org:TransferOwnership", "project:CancelDeletion", "project:SetDeletionProtection"}
	if len(extra) != len(want) {
		t.Fatalf("owner extras %v, want %v", extra, want)
	}
	for i := range want {
		if extra[i] != want[i] {
			t.Errorf("owner extras %v, want %v", extra, want)
		}
	}
}

func TestManagedDocumentsStayWithinTheDocumentLimits(t *testing.T) {
	for _, policy := range ManagedPolicies() {
		encoded, err := policy.Document().Encode()
		if err != nil || len(encoded) > MaxDocumentBytes {
			t.Errorf("%s: %d bytes, %v", policy.ID(), len(encoded), err)
			continue
		}
		parsed, err := ParseDocument(encoded)
		if err != nil {
			t.Errorf("%s does not re-parse: %v", policy.ID(), err)
			continue
		}
		again, err := Compile(policy.ID(), 1, parsed)
		if err != nil {
			t.Fatal(err)
		}
		for _, action := range authz.All() {
			if allowed(wide(again), action, "org") != allowed(wide(policy), action, "org") {
				t.Errorf("%s re-parsed differently on %s", policy.ID(), action)
			}
		}
	}
}
