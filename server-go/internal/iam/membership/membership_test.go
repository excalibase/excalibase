package membership

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/authz"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/iam"
)

var roles = []string{domain.OrgRoleViewer, domain.OrgRoleDeveloper, domain.OrgRoleAdmin, domain.OrgRoleOwner}

type answer struct {
	row *domain.OrgMember
	err error
}

func (a answer) GetOrgMember(context.Context, string, string) (*domain.OrgMember, error) {
	return a.row, a.err
}

func TestOfKeepsThreeAnswersApart(t *testing.T) {
	boom := errors.New("database down")
	noRows := fmt.Errorf("org member not found: %w", sql.ErrNoRows)
	member, err := Of(t.Context(), answer{row: &domain.OrgMember{Role: domain.OrgRoleAdmin}}, "o", "u")
	if err != nil || member == nil || member.Role != domain.OrgRoleAdmin {
		t.Fatalf("member: %+v %v", member, err)
	}
	if member, err = Of(t.Context(), answer{}, "o", "u"); member != nil || err != nil {
		t.Fatalf("not a member must be (nil, nil): %+v %v", member, err)
	}
	for _, failing := range []error{boom, noRows} {
		if member, err = Of(t.Context(), answer{err: failing}, "o", "u"); member != nil || !errors.Is(err, failing) {
			t.Fatalf("an error is never a membership: %+v %v", member, err)
		}
	}
	if !IsAbsent(noRows) || IsAbsent(boom) || IsAbsent(nil) {
		t.Fatal("IsAbsent must recognise only a missing row")
	}
}

func TestEveryRoleGrantsWhatItsManagedPolicyAllows(t *testing.T) {
	for _, role := range roles {
		grants := GrantsOf(&domain.OrgMember{Role: role})
		if grants.Policy == nil {
			t.Fatalf("%s has no managed policy", role)
		}
		for _, action := range authz.All() {
			policy := iam.Decide([]iam.Grant{{Policy: grants.Policy, Scope: iam.ScopeAll}}, action, "project/prj-a").Allowed
			if policy != grants.Holds(action) {
				t.Errorf("%s on %s: policy %v, role %v", role, action, policy, grants.Holds(action))
			}
		}
	}
}

func TestGrantsOfNothingAndOfAnUnknownRoleHoldNothing(t *testing.T) {
	for _, grants := range []Grants{GrantsOf(nil), GrantsOf(&domain.OrgMember{Role: "root"})} {
		if grants.Policy != nil || grants.AtLeast(domain.OrgRoleViewer) || grants.IsOwner() || grants.Holds(authz.OrgDelete) {
			t.Errorf("%+v holds something", grants)
		}
	}
}

func TestOwnerAddressesAreOwnersWithAnAddress(t *testing.T) {
	got := OwnerAddresses([]*domain.OrgMember{
		{Role: domain.OrgRoleOwner, Email: "a@x.test"},
		{Role: domain.OrgRoleAdmin, Email: "b@x.test"},
		{Role: domain.OrgRoleOwner},
		{Role: domain.OrgRoleOwner, Email: "c@x.test"},
	})
	if len(got) != 2 || got[0] != "a@x.test" || got[1] != "c@x.test" {
		t.Fatalf("%v", got)
	}
}

func TestOrgsAndMembersPassTheStoreAnswerThrough(t *testing.T) {
	boom := errors.New("down")
	if _, err := OrgsOf(t.Context(), orgsErr{boom}, "u"); !errors.Is(err, boom) {
		t.Fatal("orgs error lost")
	}
	if _, err := Members(t.Context(), membersErr{boom}, "o"); !errors.Is(err, boom) {
		t.Fatal("members error lost")
	}
}

type orgsErr struct{ err error }

func (o orgsErr) FindOrgsByUser(context.Context, string) ([]*domain.Org, error) { return nil, o.err }

type membersErr struct{ err error }

func (m membersErr) ListOrgMembers(context.Context, string) ([]*domain.OrgMember, error) {
	return nil, m.err
}
