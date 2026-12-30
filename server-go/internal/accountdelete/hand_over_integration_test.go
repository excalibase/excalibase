//go:build integration

package accountdelete_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/accountdelete"
	"github.com/excalibase/provisioning-poc/internal/credgen"
)

const (
	orgKept     = "org-kept"
	projKept    = "proj-kept"
	projUnnamed = "proj-unnamed"
	handStaff   = "u-zed-staff"
)

// stuckWorld is alice's deletion past its link's end with one day to spare and more: org-team is shared with bob
// (owner), carol (admin), dave (developer), erin (admin, suspended) and a service account; org-kept is hers alone.
// The deletion scheduled a project in each.
func stuckWorld(t *testing.T) *world {
	t.Helper()
	w := newWorld(t)
	w.store.SetMembers(w.pg)
	for _, id := range []string{alice, bob, carol, dave, erin, svcBot} {
		w.user(id, "user")
	}
	w.user(handStaff, "platform_admin")
	w.org(orgTeam, alice, map[string]string{bob: ownerRole, carol: "admin", dave: "developer", erin: "admin", svcBot: "admin"})
	w.org(orgKept, alice, nil)
	w.exec(`INSERT INTO abuse_suspensions (user_id, email, reason) VALUES ($1, $2, 'abuse')`, erin, erin+"@example.test")
	w.exec(`UPDATE users SET kind = 'service' WHERE id = $1`, svcBot)
	w.project(projTeam, orgTeam)
	w.project(projUnnamed, orgTeam)
	w.project(projKept, orgKept)
	w.exec(`UPDATE database_instances SET project_name = 'billing' WHERE project_id = $1`, projTeam)
	w.pendingAt(alice, false, "72 hours")
	w.exec(`UPDATE account_deletions SET queued_projects = $2::text[], scheduled_projects = $2::text[] WHERE user_id = $1`,
		alice, "{"+projTeam+","+projUnnamed+","+projKept+"}")
	for _, org := range []string{orgTeam, orgKept} {
		// Cut to day 20 by the deletion.
		w.exec(`INSERT INTO retained_backups (project_id, org_id, deployment_mode, deleted_at, purge_after)
			SELECT 'gone-' || $1, $1, 'k8s', now() - interval '1 day', requested_at + interval '20 days' FROM account_deletions WHERE user_id = $2`, org, alice)
	}
	return w
}

func (w *world) claim() *accountdelete.SchedulingClaim {
	w.t.Helper()
	claim, err := w.store.ClaimScheduling(context.Background(), alice)
	if err != nil || claim == nil {
		w.t.Fatalf("claim %+v %v", claim, err)
	}
	return claim
}

func (w *world) untouched(label string) {
	w.t.Helper()
	w.expect(label, []countCheck{
		{`SELECT count(*) FROM orgs WHERE id = 'org-team' AND owner_id = 'u-alice'`, 1},
		{`SELECT cardinality(queued_projects) + cardinality(scheduled_projects) FROM account_deletions`, 6},
		{`SELECT count(*) FROM database_instances WHERE deletion_protection`, 0},
		{`SELECT count(*) FROM retained_backups b, account_deletions d WHERE b.purge_after = d.requested_at + interval '20 days'`, 2},
	})
}

func staffAsks() context.Context { return credgen.Unchecked(context.Background()) }

func TestPostgres_HandOverChoiceListsOwnersThenAdminsByAddress(t *testing.T) {
	w := stuckWorld(t)
	choice, err := w.store.HandOverChoice(context.Background(), alice, orgTeam)
	if err != nil {
		t.Fatal(err)
	}
	want := []accountdelete.HandOverTaker{
		{UserID: bob, Email: bob + "@example.test", Role: "owner"},
		{UserID: carol, Email: carol + "@example.test", Role: "admin"},
	}
	if choice.OrgName != orgTeam || choice.Plan != "free" || !slices.Equal(choice.People, want) {
		t.Fatalf("choice %+v", choice)
	}
}

func TestPostgres_HandOverChoiceRefusals(t *testing.T) {
	cases := []struct {
		name  string
		setup string
		org   string
		is    func(error) bool
	}{
		{"still inside the day after the due date", `UPDATE account_deletions SET due_at = now() - interval '23 hours'`, orgTeam, isErr(accountdelete.ErrNotStuck)},
		{"the holder is owed a cancel link", `UPDATE account_deletions SET link_owed = true`, orgTeam, isErr(accountdelete.ErrNotStuck)},
		{"the leaver is suspended", `INSERT INTO abuse_suspensions (user_id, email, reason) VALUES ('u-alice', 'a@example.test', 'abuse')`, orgTeam, isErr(accountdelete.ErrOwnerSuspended)},
		{"no such org", `SELECT 1`, "org-none", isErr(accountdelete.ErrOrgNotFound)},
		{"not the leaver's org", `UPDATE orgs SET owner_id = 'u-bob' WHERE id = 'org-team'`, orgTeam, isErr(accountdelete.ErrOrgNotFound)},
		{"sign-in changed just now", `UPDATE users SET security_changed_at = now() WHERE id = 'u-alice'`, orgTeam, func(err error) bool {
			var held *accountdelete.OwnershipHeldError
			return errors.As(err, &held) && held.Until.After(time.Now())
		}},
	}
	for _, c := range cases {
		w := stuckWorld(t)
		w.exec(c.setup)
		if choice, err := w.store.HandOverChoice(context.Background(), alice, c.org); choice != nil || !c.is(err) {
			t.Errorf("%s: %+v %v", c.name, choice, err)
		}
	}
}

func isErr(want error) func(error) bool {
	return func(err error) bool { return errors.Is(err, want) }
}

func TestPostgres_HeldProjectsAreTheOrgsOwnByName(t *testing.T) {
	w := stuckWorld(t)
	w.exec(`UPDATE account_deletions SET restore_due = jsonb_build_object('proj-team', '2026-12-18T10:00:00Z')`)
	w.claim()
	held, err := w.store.HeldProjects(context.Background(), alice, orgTeam)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(held.Queued, []string{projTeam, projUnnamed}) || held.Names[projTeam] != "billing" || held.Names[projUnnamed] != projUnnamed {
		t.Fatalf("held %+v", held)
	}
	if !held.RestoreDue[projTeam].Equal(time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)) || !held.UnrecordedBefore.After(time.Now()) {
		t.Fatalf("due %v, unrecorded before %v", held.RestoreDue, held.UnrecordedBefore)
	}
	if _, err := w.store.HeldProjects(context.Background(), "u-nobody", orgTeam); err == nil {
		t.Fatal("read the projects of no deletion")
	}
}

func TestPostgres_HandOverStuckMovesOneOrgAndItsProjects(t *testing.T) {
	w := stuckWorld(t)
	moved, err := w.store.HandOverStuck(staffAsks(), w.claim(), handStaff, orgTeam, carol)
	if err != nil {
		t.Fatal(err)
	}
	if moved.FromEmail != alice+"@example.test" || moved.ToEmail != carol+"@example.test" {
		t.Fatalf("moved %+v", moved)
	}
	w.expect("moved", []countCheck{
		{`SELECT count(*) FROM orgs WHERE id = 'org-team' AND owner_id = 'u-carol'`, 1},
		{`SELECT count(*) FROM orgs WHERE id = 'org-kept' AND owner_id = 'u-alice'`, 1},
		{`SELECT count(*) FROM org_members WHERE org_id = 'org-team' AND user_id = 'u-carol' AND role = 'owner'`, 1},
		{`SELECT count(*) FROM account_deletions WHERE queued_projects = '{proj-kept}' AND scheduled_projects = '{proj-kept}'`, 1},
		{`SELECT count(*) FROM database_instances WHERE org_id = 'org-team' AND deletion_protection`, 2},
		{`SELECT count(*) FROM database_instances WHERE org_id = 'org-kept' AND deletion_protection`, 0},
		{`SELECT count(*) FROM retained_backups b, account_deletions d WHERE b.org_id = 'org-team' AND b.purge_after = d.requested_at + interval '20 days'`, 0},
		{`SELECT count(*) FROM retained_backups b, account_deletions d WHERE b.org_id = 'org-kept' AND b.purge_after = d.requested_at + interval '20 days'`, 1},
	})
}

func TestPostgres_HandOverStuckRefusedChangesNothing(t *testing.T) {
	var still *accountdelete.StillScheduledError
	cases := []struct {
		name   string
		setup  string
		to     string
		break_ func(*accountdelete.SchedulingClaim)
		is     func(error) bool
	}{
		{"the lease is another's", `SELECT 1`, carol, func(c *accountdelete.SchedulingClaim) { c.Token = "stale" }, isErr(accountdelete.ErrNotStuck)},
		{"the taker is a developer", `SELECT 1`, dave, nil, isErr(accountdelete.ErrTargetNotEligible)},
		{"a project is still scheduled", `UPDATE database_instances SET status = 'PENDING_DELETION', deletion_due_at = '2026-12-18T10:00:00Z' WHERE project_id = 'proj-team'`,
			carol, nil, func(err error) bool {
				return errors.As(err, &still) && slices.Equal(still.Projects, []string{"billing"}) &&
					still.DueAt.Equal(time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)) && still.Error() == "projects still scheduled for deletion: billing"
			}},
	}
	for _, c := range cases {
		w := stuckWorld(t)
		w.exec(c.setup)
		claim := w.claim()
		if c.break_ != nil {
			c.break_(claim)
		}
		if moved, err := w.store.HandOverStuck(staffAsks(), claim, handStaff, orgTeam, c.to); moved != nil || !c.is(err) {
			t.Errorf("%s: %+v %v", c.name, moved, err)
		}
		w.untouched(c.name)
	}
}

func TestPostgres_HandOverWithoutMembershipReadsIsRefused(t *testing.T) {
	w := stuckWorld(t)
	claim := w.claim()
	w.store.SetMembers(nil)
	if _, err := w.store.HandOverChoice(context.Background(), alice, orgTeam); err == nil {
		t.Fatal("listed with no membership reads")
	}
	if _, err := w.store.HandOverStuck(staffAsks(), claim, handStaff, orgTeam, carol); err == nil {
		t.Fatal("handed over with no membership reads")
	}
	w.untouched("no membership reads")
}

func TestPostgres_HandOverWithTheDatabaseAwayIsAnError(t *testing.T) {
	w := stuckWorld(t)
	claim := w.claim()
	if err := w.db.Close(); err != nil {
		t.Fatal(err)
	}
	if choice, err := w.store.HandOverChoice(context.Background(), alice, orgTeam); choice != nil || err == nil {
		t.Errorf("choice %+v %v", choice, err)
	}
	if _, err := w.store.HeldProjects(context.Background(), alice, orgTeam); err == nil {
		t.Error("held projects read from a closed database")
	}
	if moved, err := w.store.HandOverStuck(staffAsks(), claim, handStaff, orgTeam, carol); moved != nil || err == nil {
		t.Errorf("moved %+v %v", moved, err)
	}
}

// A write that is refused (a full disk, a lost connection) at any step leaves the org and the deletion as they were.
func TestPostgres_HandOverStuckDyingAtAnyWriteChangesNothing(t *testing.T) {
	writes := map[string]string{
		"the kept databases' date": "UPDATE ON retained_backups",
		"the protection":           "UPDATE ON database_instances",
		"the deletion's list":      "UPDATE ON account_deletions",
		"the owner":                "UPDATE ON orgs",
		"the record, last of all":  "INSERT ON org_ownership_transfers",
	}
	for name, write := range writes {
		w := stuckWorld(t)
		claim := w.claim()
		w.exec(`CREATE FUNCTION refuse_write() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE 'no space left'; END $$`)
		w.exec(`CREATE TRIGGER refuse_write BEFORE ` + write + ` FOR EACH ROW EXECUTE FUNCTION refuse_write()`)
		moved, err := w.store.HandOverStuck(staffAsks(), claim, handStaff, orgTeam, carol)
		if moved != nil || err == nil || !strings.Contains(err.Error(), "no space left") {
			t.Errorf("%s: %+v %v", name, moved, err)
		}
		w.untouched(name)
	}
}

func TestPostgres_HandOverByStaffWhoseSignInChangedIsRefused(t *testing.T) {
	w := stuckWorld(t)
	claim := w.claim()
	stale := credgen.With(context.Background(), handStaff, -1)
	if moved, err := w.store.HandOverStuck(stale, claim, handStaff, orgTeam, carol); moved != nil || !errors.Is(err, credgen.ErrStale) {
		t.Fatalf("%+v %v", moved, err)
	}
	w.untouched("a sign-in that changed")
}
