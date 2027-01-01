//go:build integration

package postgres

import (
	"context"
	"database/sql"
	"errors"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/credgen"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// memberClick adds or removes one member, and says whether it took effect.
type memberClick struct {
	do   func(m *memberRig, ctx context.Context, actor string) error
	took string
}

var memberClicks = map[string]memberClick{
	"add to the organization": {func(m *memberRig, ctx context.Context, actor string) error {
		return m.store.AddOrgMember(ctx, &domain.OrgMember{OrgID: writeOrgID, UserID: "u-fresh", Role: domain.OrgRoleDeveloper, AddedBy: actor})
	}, `SELECT EXISTS (SELECT 1 FROM org_members WHERE org_id = 'org-w' AND user_id = 'u-fresh')`},
	"remove from the organization": {func(m *memberRig, ctx context.Context, actor string) error {
		return m.store.RemoveOrgMember(ctx, m.change(actor, "u-dev"))
	}, `SELECT NOT EXISTS (SELECT 1 FROM org_members WHERE org_id = 'org-w' AND user_id = 'u-dev')`},
	"add to a project": {func(m *memberRig, ctx context.Context, actor string) error {
		return m.store.AddProjectMember(ctx, &domain.ProjectMember{ProjectID: m.project, OrgID: writeOrgID, UserID: "u-dev", Role: domain.ProjectRoleViewer, AddedBy: actor})
	}, `SELECT EXISTS (SELECT 1 FROM project_members WHERE user_id = 'u-dev')`},
	"remove from a project": {func(m *memberRig, ctx context.Context, actor string) error {
		return m.store.RemoveProjectMember(ctx, m.project, m.change(actor, "u-on"))
	}, `SELECT NOT EXISTS (SELECT 1 FROM project_members WHERE user_id = 'u-on')`},
}

// memberRig is an organization with an Admin, a second Admin and a developer, and a project with one member.
type memberRig struct {
	*iamEnv
	project string
}

func newMemberRig(t *testing.T) *memberRig {
	t.Helper()
	m := &memberRig{iamEnv: newIAMEnv(t), project: "db-members"}
	m.member("u-adm", domain.OrgRoleAdmin)
	m.member("u-adm2", domain.OrgRoleAdmin)
	m.member("u-dev", domain.OrgRoleDeveloper)
	m.member("u-on", domain.OrgRoleDeveloper)
	m.outsider("u-fresh")
	container := containerOnly(t, m.store, writeOrgID, domain.ProjectActive)
	if err := v2InsertDatabase(m.store, container, instanceRow(m.project, writeOrgID)); err != nil {
		t.Fatal(err)
	}
	if err := m.store.AddProjectMember(m.ctx(), &domain.ProjectMember{ProjectID: m.project, OrgID: writeOrgID, UserID: "u-on", Role: domain.ProjectRoleViewer, AddedBy: m.owner}); err != nil {
		t.Fatal(err)
	}
	return m
}

func (m *memberRig) took(click memberClick) bool {
	m.t.Helper()
	var took bool
	if err := m.store.db.QueryRow(click.took).Scan(&took); err != nil {
		m.t.Fatal(err)
	}
	return took
}

// A member change follows the rights as they are when it is saved, like every other change of an organization.
func TestAMemberChangeFollowsTheRightsAsTheyAreWhenItIsSaved(t *testing.T) {
	rightsGone := map[string]string{
		"demoted": `UPDATE org_members SET role = 'viewer' WHERE org_id = $1 AND user_id = $2`,
		"removed": `DELETE FROM org_members WHERE org_id = $1 AND user_id = $2`,
	}
	for name, click := range memberClicks {
		for how, change := range rightsGone {
			t.Run(name+" "+how, func(t *testing.T) {
				m := newMemberRig(t)
				tx := m.inProgress(change)
				run := goRun(func() error { return click.do(m, m.ctx(), "u-adm") })
				run.settle(t, m.store)
				mustCommit(t, tx)
				wantRefusal(t, name, run.result(), storage.ErrActorNotAllowed)
				if m.took(click) {
					t.Error("the change was made all the same")
				}
			})
		}
	}
}

// inProgress is a change of the Admin's membership that holds the people and the project and is not committed yet.
func (m *memberRig) inProgress(change string) *sql.Tx {
	m.t.Helper()
	tx, err := m.store.db.Begin()
	if err != nil {
		m.t.Fatal(err)
	}
	m.t.Cleanup(func() { _ = tx.Rollback() })
	if err := lockPeople(context.Background(), tx, writeOrgID, []string{"u-adm", "u-dev", "u-on", "u-fresh"}); err != nil {
		m.t.Fatal(err)
	}
	for _, held := range []string{`SELECT 1 FROM projects FOR UPDATE`, `SELECT 1 FROM project_members FOR UPDATE`} {
		if _, err := tx.Exec(held); err != nil {
			m.t.Fatal(err)
		}
	}
	if _, err := tx.Exec(change, writeOrgID, "u-adm"); err != nil {
		m.t.Fatal(err)
	}
	return tx
}

// An add to a project never holds up a change of the person who adds.
func TestTheAddersRemovalDoesNotWaitForTheirAddToAProject(t *testing.T) {
	m := newMemberRig(t)
	click := memberClicks["add to a project"]
	tx, err := m.store.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback() //nolint:errcheck // rollback after a commit is a no-op
	if _, err := tx.Exec(`SELECT 1 FROM projects FOR UPDATE`); err != nil {
		t.Fatal(err)
	}
	run := goRun(func() error { return click.do(m, m.ctx(), "u-adm") })
	run.settle(t, m.store)
	if err := m.store.RemoveOrgMember(m.ctx(), m.change(m.owner, "u-adm")); err != nil {
		t.Fatal(err)
	}
	mustCommit(t, tx)
	wantRefusal(t, "add to a project", run.result(), storage.ErrActorNotAllowed)
	if m.took(click) {
		t.Error("the member was added all the same")
	}
}

func TestAMemberChangeByWhoeverMayMakeItIsMade(t *testing.T) {
	for name, click := range memberClicks {
		for _, actor := range []string{testUser1, "u-adm"} {
			t.Run(name+" "+actor, func(t *testing.T) {
				m := newMemberRig(t)
				if err := click.do(m, m.ctx(), actor); err != nil || !m.took(click) {
					t.Errorf("%v, made %v", err, m.took(click))
				}
			})
		}
		t.Run(name+" a developer", func(t *testing.T) {
			m := newMemberRig(t)
			wantRefusal(t, name, click.do(m, m.ctx(), "u-on"), storage.ErrActorNotAllowed)
			if m.took(click) {
				t.Error("made by somebody without the right")
			}
		})
	}
}

// A sign-in from before the account's credentials were reset changes no member.
func TestAnOldSignInChangesNoMember(t *testing.T) {
	for name, click := range memberClicks {
		t.Run(name, func(t *testing.T) {
			m := newMemberRig(t)
			signedIn := credgen.With(context.Background(), "u-adm", 0)
			mustExec(t, m.store, `UPDATE users SET credential_generation = credential_generation + 1 WHERE id = 'u-adm'`)
			wantRefusal(t, name, click.do(m, signedIn, "u-adm"), credgen.ErrStale)
			if m.took(click) {
				t.Error("the change was made all the same")
			}
		})
	}
}

// Two Admins remove the same member at once: one removal is made, and nobody gets a failure.
func TestTwoRemovalsOfOneMemberAtOnce(t *testing.T) {
	for name, second := range map[string]error{"remove from the organization": storage.ErrOrgMemberNotFound, "remove from a project": nil} {
		t.Run(name, func(t *testing.T) {
			m, click := newMemberRig(t), memberClicks[name]
			one := goRun(func() error { return click.do(m, m.ctx(), "u-adm") })
			two := goRun(func() error { return click.do(m, m.ctx(), "u-adm2") })
			first, last := one.result(), two.result()
			if first != nil {
				first, last = last, first
			}
			if first != nil || !errors.Is(last, second) || !m.took(click) {
				t.Errorf("%v and %v, want one made and the other %v", first, last, second)
			}
		})
	}
}

// Whoever asks, the last owner stays; a member still leaves without any right over members.
func TestTheLastOwnerStaysAndAMemberStillLeaves(t *testing.T) {
	m := newMemberRig(t)
	wantRefusal(t, "the last owner leaves", m.store.RemoveOrgMember(m.ctx(), m.change(m.owner, m.owner)), storage.ErrLastOwner)
	wantRefusal(t, "an Admin removes the last owner", m.store.RemoveOrgMember(m.ctx(), m.change("u-adm", m.owner)), storage.ErrLastOwner)
	if err := m.store.RemoveOrgMember(m.ctx(), m.change("u-dev", "u-dev")); err != nil {
		t.Errorf("a developer leaves: %v", err)
	}
}

// Two Admins who remove each other leave one.
func TestTwoAdminsWhoRemoveEachOtherLeaveOne(t *testing.T) {
	m := newMemberRig(t)
	one := goRun(func() error { return m.store.RemoveOrgMember(m.ctx(), m.change("u-adm", "u-adm2")) })
	two := goRun(func() error { return m.store.RemoveOrgMember(m.ctx(), m.change("u-adm2", "u-adm")) })
	first, last := one.result(), two.result()
	if first != nil {
		first, last = last, first
	}
	if first != nil || !errors.Is(last, storage.ErrActorNotAllowed) {
		t.Errorf("%v and %v, want one removed and the other refused", first, last)
	}
}

func TestAMemberChangeInAnOrganizationThatIsGone(t *testing.T) {
	m := newMemberRig(t)
	gone := storage.MemberChange{OrgID: "org-gone", ActorID: m.owner, UserID: "u-on"}
	wantRefusal(t, "remove", m.store.RemoveProjectMember(m.ctx(), m.project, gone), storage.ErrOrgNotFound)
	wantRefusal(t, "add", m.store.AddProjectMember(m.ctx(), &domain.ProjectMember{ProjectID: m.project, OrgID: "org-gone", UserID: "u-dev", Role: domain.ProjectRoleViewer, AddedBy: m.owner}), storage.ErrOrgNotFound)
}
