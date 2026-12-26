//go:build integration

package accountdelete_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/credgen"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

func uncheckedContext() context.Context { return credgen.Unchecked(context.Background()) }

// helperWorld is alice's org with one live database, handed to the helper dave, who then removed alice.
type helperWorld struct {
	*serviceWorld
	// scheduled counts the schedules asked for since watchSchedules.
	scheduled []string
}

func newHelperWorld(t *testing.T) *helperWorld {
	t.Helper()
	sw := newServiceWorld(t)
	w := sw.world
	w.user(dave, "user")
	w.org(orgTeam, alice, map[string]string{dave: "admin"})
	w.project(projTeam, orgTeam)
	ctx := uncheckedContext()
	_, err := w.store.TransferOwnership(ctx, orgTeam, alice, dave)
	w.must(err)
	w.must(w.pg.RemoveOrgMember(ctx, storage.MemberChange{OrgID: orgTeam, ActorID: dave, UserID: alice}))
	return &helperWorld{serviceWorld: sw}
}

func (h *helperWorld) helperAsksToBeDeleted(deleteNow bool) {
	h.t.Helper()
	_, err := h.svc.Request(uncheckedContext(), dave, deleteNow)
	h.must(err)
}

func (h *helperWorld) aliceTakesTheOrgBack() {
	h.t.Helper()
	h.moveAddress(uncheckedContext(), time.Now())
	h.undo(uncheckedContext())
	if owner := h.ownerOf(orgTeam); owner != alice {
		h.t.Fatalf("the org belongs to %s after the undo", owner)
	}
}

func (h *helperWorld) watchSchedules() {
	h.projects.onSchedule = func(projectID string) error {
		h.scheduled = append(h.scheduled, projectID)
		return nil
	}
}

// What the helper's deletion scheduled comes back with the organization, and the sweep schedules nothing of it again.
func TestService_UndoTakesTheDatabasesOutOfTheHelpersDeletion(t *testing.T) {
	h := newHelperWorld(t)
	h.helperAsksToBeDeleted(false)
	if status := h.status(projTeam); status != string(domain.StatusPendingDeletion) {
		t.Fatalf("the helper's deletion left the database %s", status)
	}
	// A copy of a database deleted earlier, kept until the day the helper's request gives it.
	h.exec(`INSERT INTO retained_backups (project_id, org_id, deployment_mode, deleted_at, purge_after)
		SELECT 'proj-old', $1, 'k8s', now(), requested_at + interval '20 days' FROM account_deletions WHERE user_id = $2`, orgTeam, dave)
	h.aliceTakesTheOrgBack()
	h.watchSchedules()
	if h.count(`SELECT count(*) FROM account_deletions WHERE user_id = $1 AND (scheduled_projects <> '{}' OR queued_projects <> '{}')`, dave) != 0 {
		t.Fatal("the helper's deletion still names the returned database")
	}
	if h.count(`SELECT count(*) FROM retained_backups WHERE purge_after = deleted_at + make_interval(secs => $1)`, storage.RetainedServiceBackupPeriod.Seconds()) != 1 {
		t.Fatal("the kept copy still ends on the helper's day")
	}

	h.svc.RunDue(uncheckedContext())
	h.svc.RunDue(uncheckedContext())

	if len(h.scheduled) != 0 {
		t.Fatalf("the helper's deletion scheduled %v again", h.scheduled)
	}
	if status := h.status(projTeam); status != string(domain.StatusActive) {
		t.Fatalf("the returned database is %s", status)
	}
	if h.count(`SELECT count(*) FROM account_deletions WHERE user_id = $1`, alice) != 0 {
		t.Fatal("the restore of the returned database stayed open")
	}
}

// A schedule that had not happened yet, or a delete-now still to be carried out, no longer touches the database.
func TestService_HelpersDeletionLeavesAReturnedDatabaseAlone(t *testing.T) {
	for name, deleteNow := range map[string]bool{"after the grace": false, "delete now": true} {
		t.Run(name, func(t *testing.T) {
			h := newHelperWorld(t)
			fails := errors.New("not yet")
			h.projects.onSchedule = func(string) error { return fails }
			h.projects.onDeleteNow = func(string) error { return fails }
			h.helperAsksToBeDeleted(deleteNow)
			h.aliceTakesTheOrgBack()
			h.watchSchedules()
			h.projects.onDeleteNow = nil

			h.svc.RunDue(uncheckedContext())

			if len(h.scheduled) != 0 || slices.Contains(h.projects.deletedNow, projTeam) {
				t.Fatalf("scheduled %v, deleted at once %v", h.scheduled, h.projects.deletedNow)
			}
			if status := h.status(projTeam); status != string(domain.StatusActive) {
				t.Fatalf("the returned database is %s", status)
			}
		})
	}
}

// A pass already working through the helper's list when the organization goes back leaves the rest of it alone.
func TestService_AScheduleUnderwayStopsAtAReturnedDatabase(t *testing.T) {
	for name, deleteNow := range map[string]bool{"after the grace": false, "delete now": true} {
		t.Run(name, func(t *testing.T) {
			h := newHelperWorld(t)
			// The helper's own database sorts first; the organization is taken back while it is being handled.
			h.org("org-helper", dave, nil)
			h.project("proj-helper", "org-helper")
			var handled []string
			during := func(projectID string) error {
				handled = append(handled, projectID)
				if projectID == "proj-helper" {
					h.aliceTakesTheOrgBack()
				}
				return nil
			}
			h.projects.onSchedule, h.projects.onDeleteNow = during, during

			h.helperAsksToBeDeleted(deleteNow)

			if !slices.Equal(handled, []string{"proj-helper"}) {
				t.Fatalf("the helper's deletion handled %v", handled)
			}
		})
	}
}
