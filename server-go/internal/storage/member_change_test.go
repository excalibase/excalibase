package storage

import (
	"errors"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

func TestMemberChangeRefusal(t *testing.T) {
	twoOwners := map[string]string{"alice": domain.OrgRoleOwner, "carol": domain.OrgRoleOwner}
	oneOwner := map[string]string{"alice": domain.OrgRoleOwner}
	withDev := map[string]string{"alice": domain.OrgRoleOwner, "dev": domain.OrgRoleDeveloper}
	cases := []struct {
		name          string
		roles         map[string]string
		actor, target string
		newRole       string
		want          error
	}{
		{"unknown member", oneOwner, "alice", "ghost", domain.OrgRoleViewer, ErrOrgMemberNotFound},
		{"anyone changes a non-owner", withDev, "bob", "dev", domain.OrgRoleViewer, nil},
		{"anyone removes a non-owner", withDev, "bob", "dev", "", nil},
		{"owner demotes another owner", twoOwners, "alice", "carol", domain.OrgRoleAdmin, nil},
		{"owner removes another owner", twoOwners, "alice", "carol", "", nil},
		{"owner leaves while another stays", twoOwners, "alice", "alice", "", nil},
		{"non-owner demotes an owner", twoOwners, "bob", "carol", domain.OrgRoleAdmin, ErrOwnerOnly},
		{"non-owner removes an owner", twoOwners, "bob", "carol", "", ErrOwnerOnly},
		{"no caller named", twoOwners, "", "carol", "", ErrOwnerOnly},
		{"non-owner keeps an owner an owner", twoOwners, "bob", "carol", domain.OrgRoleOwner, ErrOwnerOnly},
		{"last owner leaves", oneOwner, "alice", "alice", "", ErrLastOwner},
		{"non-owner on the last owner", oneOwner, "bob", "alice", domain.OrgRoleViewer, ErrLastOwner},
		{"last owner stays an owner", oneOwner, "alice", "alice", domain.OrgRoleOwner, nil},
	}
	for _, c := range cases {
		change := MemberChange{OrgID: "org", ActorID: c.actor, UserID: c.target}
		if got := MemberChangeRefusal(c.roles, change, c.newRole, ""); !errors.Is(got, c.want) || (c.want == nil && got != nil) {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
}

func TestMemberChangeRefusalKeepsTheAccountableOwner(t *testing.T) {
	twoOwners := map[string]string{"alice": domain.OrgRoleOwner, "carol": domain.OrgRoleOwner}
	below := map[string]string{"alice": domain.OrgRoleAdmin, "carol": domain.OrgRoleOwner}
	cases := []struct {
		name    string
		roles   map[string]string
		actor   string
		newRole string
		want    error
	}{
		{"removed by another owner", twoOwners, "carol", "", ErrAccountableOwner},
		{"leaving", twoOwners, "alice", "", ErrAccountableOwner},
		{"demoted", twoOwners, "carol", domain.OrgRoleAdmin, ErrAccountableOwner},
		{"stays an owner", twoOwners, "carol", domain.OrgRoleOwner, nil},
		{"removed while below owner", below, "carol", "", ErrAccountableOwner},
		{"role changed while below owner", below, "carol", domain.OrgRoleOwner, nil},
	}
	for _, c := range cases {
		change := MemberChange{OrgID: "org", ActorID: c.actor, UserID: "alice"}
		if got := MemberChangeRefusal(c.roles, change, c.newRole, "alice"); !errors.Is(got, c.want) || (c.want == nil && got != nil) {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
}
