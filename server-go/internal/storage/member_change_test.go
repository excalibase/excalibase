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
		if got := MemberChangeRefusal(c.roles, change, c.newRole); !errors.Is(got, c.want) || (c.want == nil && got != nil) {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
}
