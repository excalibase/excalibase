//go:build integration

package postgres

import (
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/iam"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

const inviteOnlyDocument = `{"version":1,"statements":[{"effect":"allow","actions":["iam:InviteMember"],"resources":["*"]}]}`

func (e *iamEnv) inviteAs(sender, address, role string) (string, error) {
	hash := "hash-as-" + address + "-" + role
	return hash, e.store.CreatePendingInvite(e.ctx(), &domain.PendingInvite{OrgID: writeOrgID, Email: address + "@test.com",
		Role: role, InvitedBy: sender, TokenHash: hash, ExpiresAt: &domain.FlexTime{Time: time.Now().Add(time.Hour)}})
}

func TestNobodyInvitesWithARoleThatAllowsMoreThanTheyMayDo(t *testing.T) {
	env := newIAMEnv(t)
	policy := env.ownerPolicy("inviting", inviteOnlyDocument)
	viewer, developer := env.member("u-viewer", domain.OrgRoleViewer), env.member("u-developer", domain.OrgRoleDeveloper)
	env.mustAttach(viewer, customOf(policy), iam.ScopeAll)
	env.mustAttach(developer, customOf(policy), iam.ScopeAll)
	admin := env.admin("u-admin")
	cases := []struct {
		name, sender, role string
		refused            bool
	}{
		{"viewer invites viewer", viewer, domain.OrgRoleViewer, false},
		{"viewer invites developer", viewer, domain.OrgRoleDeveloper, true},
		{"viewer invites admin", viewer, domain.OrgRoleAdmin, true},
		{"developer invites developer", developer, domain.OrgRoleDeveloper, false},
		{"developer invites admin", developer, domain.OrgRoleAdmin, true},
		{"admin invites admin", admin, domain.OrgRoleAdmin, false},
		{"admin invites viewer", admin, domain.OrgRoleViewer, false},
		{"owner invites admin", env.owner, domain.OrgRoleAdmin, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := env.inviteAs(c.sender, c.sender+"-new", c.role)
			if c.refused {
				wantRefusal(t, c.name, err, storage.ErrBeyondActor)
			} else if err != nil {
				t.Fatal(err)
			}
		})
	}
}

// An Admin who becomes somebody who may only invite keeps the invites that fit, and loses the ones that do not.
func TestALoweredAdminLosesTheInvitesAboveTheirNewRights(t *testing.T) {
	env := newIAMEnv(t)
	policy := env.ownerPolicy("inviting", inviteOnlyDocument)
	sender := env.admin("u-sender")
	above, err := env.inviteAs(sender, "above", domain.OrgRoleAdmin)
	if err != nil {
		t.Fatal(err)
	}
	fits, err := env.inviteAs(sender, "fits", domain.OrgRoleViewer)
	if err != nil {
		t.Fatal(err)
	}
	env.mustAttach(sender, customOf(policy), iam.ScopeAll)
	if err := env.store.UpdateOrgMemberRole(env.ctx(), env.change(env.owner, sender), domain.OrgRoleViewer); err != nil {
		t.Fatal(err)
	}
	if left := env.pendingFrom(writeOrgID, sender); left != 1 {
		t.Errorf("%d invites left, want only the one that fits", left)
	}
	wantRefusal(t, "accept above", env.accept(above, env.outsider("u-above")), storage.ErrInviteInvalid)
	if err := env.accept(fits, env.outsider("u-fits")); err != nil {
		t.Errorf("an invite that fits stays good: %v", err)
	}
}

func TestNobodyGivesARoleThatAllowsMoreThanTheyMayDo(t *testing.T) {
	changes := map[string]func(e *iamEnv, change storage.MemberChange, role string) error{
		"member role": func(e *iamEnv, change storage.MemberChange, role string) error {
			return e.store.UpdateOrgMemberRole(e.ctx(), change, role)
		},
		"principal role": func(e *iamEnv, change storage.MemberChange, role string) error {
			return e.store.ChangePrincipalRole(e.ctx(), change, role)
		},
	}
	for name, change := range changes {
		t.Run(name, func(t *testing.T) {
			env := newIAMEnv(t)
			policy := env.ownerPolicy("roles", `{"version":1,"statements":[{"effect":"allow","actions":["iam:UpdateMember"],"resources":["*"]}]}`)
			developer, other := env.member("u-developer", domain.OrgRoleDeveloper), env.member("u-other", domain.OrgRoleViewer)
			env.mustAttach(developer, customOf(policy), iam.ScopeAll)
			for _, target := range []string{developer, other} {
				wantRefusal(t, target+" to admin", change(env, env.change(developer, target), domain.OrgRoleAdmin), storage.ErrBeyondActor)
			}
			if err := change(env, env.change(developer, other), domain.OrgRoleDeveloper); err != nil {
				t.Errorf("a role the actor holds themselves: %v", err)
			}
			if err := change(env, env.change(env.admin("u-admin"), other), domain.OrgRoleAdmin); err != nil {
				t.Errorf("an admin makes an admin: %v", err)
			}
		})
	}
}

// An invite filed before the rule, by somebody who may invite but not give that role, is refused when redeemed.
func TestAnInviteAboveTheSendersRightsIsNotRedeemed(t *testing.T) {
	env := newIAMEnv(t)
	policy := env.ownerPolicy("inviting", inviteOnlyDocument)
	sender := env.member("u-viewer", domain.OrgRoleViewer)
	env.mustAttach(sender, customOf(policy), iam.ScopeAll)
	hash := env.invite(writeOrgID, sender, "above")
	person := env.outsider("u-above")
	wantRefusal(t, "accept", env.accept(hash, person), storage.ErrInviteInvalid)
	if role := env.rowRole(person); role != "" {
		t.Errorf("joined as %q", role)
	}
}

// The route asked before the change began; the actor may have been lowered since.
func TestSomebodyWhoMayNoLongerChangeRolesChangesNone(t *testing.T) {
	env := newIAMEnv(t)
	actor, other := env.member("u-lowered", domain.OrgRoleViewer), env.admin("u-other")
	err := env.store.UpdateOrgMemberRole(env.ctx(), env.change(actor, other), domain.OrgRoleViewer)
	wantRefusal(t, "member role", err, storage.ErrActorNotAllowed)
	err = env.store.ChangePrincipalRole(env.ctx(), env.change(actor, other), domain.OrgRoleViewer)
	wantRefusal(t, "principal role", err, storage.ErrActorNotAllowed)
	if role := env.rowRole(other); role != domain.OrgRoleAdmin {
		t.Errorf("role is now %q", role)
	}
}

// Two admins lower each other at once: the one who comes second may no longer change roles.
func TestAdminsLoweringEachOtherAtOnce(t *testing.T) {
	env := newIAMEnv(t)
	for round := range 20 {
		first, second := env.admin(fmt.Sprintf("u-first-%d", round)), env.admin(fmt.Sprintf("u-second-%d", round))
		lower := func(actor, target string) func() error {
			return func() error {
				return env.store.UpdateOrgMemberRole(env.ctx(), env.change(actor, target), domain.OrgRoleViewer)
			}
		}
		one, two := goRun(lower(first, second)), goRun(lower(second, first))
		errOne, errTwo := one.result(), two.result()
		if (errOne == nil) == (errTwo == nil) {
			t.Fatalf("round %d: want exactly one to land, got %v and %v", round, errOne, errTwo)
		}
		wantRefusal(t, "the second", errors.Join(errOne, errTwo), storage.ErrActorNotAllowed)
	}
}

// The platform's own principal holds no membership, and invites and changes roles.
func TestAServicePrincipalInvitesAndChangesRoles(t *testing.T) {
	env := newIAMEnv(t)
	service := env.outsider("u-platform")
	if _, err := env.store.db.Exec(`UPDATE users SET kind = $1 WHERE id = $2`, domain.UserKindService, service); err != nil {
		t.Fatal(err)
	}
	hash, err := env.inviteAs(service, "invited", domain.OrgRoleAdmin)
	if err != nil {
		t.Fatal(err)
	}
	if err := env.accept(hash, env.outsider("u-invited")); err != nil {
		t.Fatal(err)
	}
	member := env.member("u-member", domain.OrgRoleViewer)
	if err := env.store.UpdateOrgMemberRole(env.ctx(), env.change(service, member), domain.OrgRoleDeveloper); err != nil {
		t.Errorf("member role: %v", err)
	}
}

// A deny on one project overlaps every role that would allow the denied action there.
func TestAnAdminWithADenyOnOneProject(t *testing.T) {
	cases := []struct {
		name, action string
		refused      []string
	}{
		{"everything", "*", []string{domain.OrgRoleViewer, domain.OrgRoleDeveloper, domain.OrgRoleAdmin}},
		{"delete project", "project:Delete", []string{domain.OrgRoleAdmin}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			env := newIAMEnv(t)
			policy := env.ownerPolicy("fenced", `{"version":1,"statements":[{"effect":"deny","actions":["`+c.action+`"],"resources":["*"]}]}`)
			sender := env.admin("u-fenced")
			env.mustAttach(sender, customOf(policy), iam.ProjectScope("proj-one"))
			for _, role := range []string{domain.OrgRoleViewer, domain.OrgRoleDeveloper, domain.OrgRoleAdmin} {
				_, err := env.inviteAs(sender, role+"-new", role)
				if slices.Contains(c.refused, role) {
					wantRefusal(t, "invite "+role, err, storage.ErrBeyondActor)
				} else if err != nil {
					t.Errorf("invite %s: %v", role, err)
				}
			}
		})
	}
}
