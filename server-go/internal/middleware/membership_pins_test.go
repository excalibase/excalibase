package middleware

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/authz"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

type standingOrgs struct {
	storage.OrgStore
	member *domain.OrgMember
	err    error
}

func (s standingOrgs) GetOrgMember(context.Context, string, string) (*domain.OrgMember, error) {
	return s.member, s.err
}

// What the store says about the caller decides the access: a member keeps the
// role the store holds; no row and a wrapped ErrNoRows resolve to no access;
// every failed read is an error, which a request gate answers 404 (503 when
// unavailable) and a caller that revokes must not read as a lost role.
func TestPinResolveProjectAccessByStanding(t *testing.T) {
	member := func(role string) *domain.OrgMember {
		return &domain.OrgMember{OrgID: testOrg, UserID: "u1", Role: role}
	}
	noRows := fmt.Errorf("org member not found: %w", sql.ErrNoRows)
	cases := []struct {
		name        string
		orgs        standingOrgs
		wantRole    string
		wantAccess  bool
		wantErrored bool
	}{
		{"owner", standingOrgs{member: member("owner")}, "owner", true, false},
		{"admin", standingOrgs{member: member("admin")}, "admin", true, false},
		{"developer", standingOrgs{member: member("developer")}, "developer", true, false},
		{"viewer", standingOrgs{member: member("viewer")}, "viewer", true, false},
		{"non-member", standingOrgs{}, "", false, false},
		{"no rows", standingOrgs{err: noRows}, "", false, false},
		{"store error", standingOrgs{err: errors.New("down")}, "", false, true},
		{"unavailable", standingOrgs{err: context.DeadlineExceeded}, "", false, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			inst, _ := storesWithMember("u1", "owner")
			access, err := resolveProjectAccess(t.Context(), memberUser("u1"), nil, testProject, inst, tc.orgs, nil)
			if (err != nil) != tc.wantErrored || (access != nil) != tc.wantAccess {
				t.Fatalf("access=%v err=%v", access, err)
			}
			if access != nil && access.Member.Role != tc.wantRole {
				t.Fatalf("role %q, want %q", access.Member.Role, tc.wantRole)
			}
		})
	}
}

func TestPinProjectAccessRoleDecisions(t *testing.T) {
	ladder := []string{"viewer", "developer", "admin", "owner"}
	for rank, role := range ladder {
		access := &ProjectAccess{Member: &domain.OrgMember{Role: role}}
		for wantRank, minRole := range ladder {
			if got := access.RoleAtLeast(minRole); got != (rank >= wantRank) {
				t.Errorf("%s at least %s = %v", role, minRole, got)
			}
		}
		if access.May(authz.OrgDelete) != (role == "owner") {
			t.Errorf("%s may OrgDelete = %v", role, access.May(authz.OrgDelete))
		}
	}
	for _, none := range []*ProjectAccess{{}, {Member: &domain.OrgMember{Role: "root"}}} {
		if none.RoleAtLeast("viewer") || none.May(authz.OrgDelete) {
			t.Errorf("no or unknown role must hold nothing: %+v", none.Member)
		}
	}
	if !(&ProjectAccess{PlatformAdmin: true}).RoleAtLeast("owner") {
		t.Error("platform admin satisfies every role")
	}
}
