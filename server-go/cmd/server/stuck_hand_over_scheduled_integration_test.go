//go:build integration

package main

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/service"
)

// A hand over that answers 200 leaves no project of the organization scheduled for deletion (EXC-1324).

const reportsDB = "p-reports"

func (w *handOverWorld) addReports() {
	w.t.Helper()
	if err := w.pg.Create(&domain.DatabaseInstance{ProjectID: reportsDB, ProjectName: "reports", OrgID: leaverOrg,
		Status: string(domain.StatusActive), DBType: domain.PostgreSQL, DeploymentMode: domain.ModeK8s, Namespace: "ns-reports"}); err != nil {
		w.t.Fatal(err)
	}
}

func (w *handOverWorld) scheduled(projectID string) bool {
	w.t.Helper()
	return w.count(`SELECT count(*) FROM database_instances WHERE project_id = $1 AND status = 'PENDING_DELETION'`, projectID) == 1
}

// noneScheduled is what a 200 promises.
func (w *handOverWorld) noneScheduled() {
	w.t.Helper()
	if n := w.count(`SELECT count(*) FROM database_instances WHERE org_id = $1 AND (status = 'PENDING_DELETION' OR deletion_due_at IS NOT NULL)`, leaverOrg); n != 0 {
		w.t.Fatalf("%d projects are still scheduled for deletion after the hand over", n)
	}
}

// The platform died after a schedule and before it recorded the date, so an older date is on record.
func (w *handOverWorld) oldDateOnRecord() {
	w.t.Helper()
	w.exec(`UPDATE account_deletions SET restore_due = jsonb_build_object($2::text, now() - interval '20 days') WHERE user_id = $1`, leaver, leaverDB)
}

func TestStaffHandOver_AnOldDateOnRecord(t *testing.T) {
	w := newHandOverWorld(t)
	w.stuck()
	w.oldDateOnRecord()
	if !w.scheduled(leaverDB) {
		t.Fatalf("setup: not scheduled: %s", w.row().Status)
	}
	if res := w.handOver(staff, colleague); res.Code != http.StatusOK {
		t.Fatalf("%d %s", res.Code, res.Body.String())
	}
	w.noneScheduled()
	w.handedOverAndDeleted()
}

// Two projects, one of which cannot come back: the plan has one slot. The answer names it, and works later.
func TestStaffHandOver_TwoProjectsOneCannotComeBack(t *testing.T) {
	w := newHandOverWorld(t)
	w.stuck()
	w.addReports()
	w.oldDateOnRecord()
	w.exec(`UPDATE database_instances SET status = 'PENDING_DELETION', deletion_scheduled_at = now(), deletion_due_at = now() + interval '7 days' WHERE project_id = $1`, reportsDB)
	w.exec(`UPDATE account_deletions SET queued_projects = array_append(queued_projects, $2) WHERE user_id = $1`, leaver, reportsDB)
	res := w.handOver(staff, colleague)
	// The projects are brought back in the deletion's order: billing takes the one slot.
	if res.Code != http.StatusConflict || !strings.Contains(res.Body.String(), "“reports”") {
		t.Fatalf("%d %s", res.Code, res.Body.String())
	}
	w.unchanged()
	if !w.scheduled(reportsDB) {
		t.Fatal("setup: the second project came back")
	}
	w.exec(`UPDATE orgs SET tier = 'STANDARD' WHERE id = $1`, leaverOrg)
	if res := w.handOver(staff, colleague); res.Code != http.StatusOK {
		t.Fatalf("again: %d %s", res.Code, res.Body.String())
	}
	w.noneScheduled()
	w.handedOverAndDeleted()
}

// Somebody in the organization deleted a project: the hand over does not undo that, and does not move over it.
func TestStaffHandOver_AProjectSomebodyElseDeleted(t *testing.T) {
	w := newHandOverWorld(t)
	w.stuck()
	w.exec(`UPDATE orgs SET tier = 'STANDARD' WHERE id = $1`, leaverOrg)
	w.addReports()
	ctx := context.Background()
	if _, err := w.prov.ScheduleDeletion(ctx, reportsDB, service.DeprovisionOptions{}); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		res := w.handOver(staff, colleague)
		if res.Code != http.StatusConflict {
			t.Fatalf("%d %s", res.Code, res.Body.String())
		}
		for _, want := range []string{"Nothing was handed over", "“reports”", "scheduled for deletion", "UTC"} {
			if !strings.Contains(res.Body.String(), want) {
				t.Fatalf("the answer does not say %q: %s", want, res.Body.String())
			}
		}
		if strings.Contains(res.Body.String(), "billing") {
			t.Fatalf("the answer names a project that came back: %s", res.Body.String())
		}
		w.unchanged()
		if !w.scheduled(reportsDB) {
			t.Fatal("the hand over undid somebody else's deletion")
		}
	}
	if err := w.prov.CancelDeletion(ctx, reportsDB); err != nil {
		t.Fatal(err)
	}
	if res := w.handOver(staff, colleague); res.Code != http.StatusOK {
		t.Fatalf("after its deletion was cancelled: %d %s", res.Code, res.Body.String())
	}
	w.noneScheduled()
	w.handedOverAndDeleted()
}

// A project is deleted while the others are being brought back: it is read again with the organization locked.
func TestStaffHandOver_AProjectDeletedMeanwhile(t *testing.T) {
	w := newHandOverWorld(t)
	w.stuck()
	w.exec(`UPDATE orgs SET tier = 'STANDARD' WHERE id = $1`, leaverOrg)
	w.addReports()
	w.exec(`CREATE FUNCTION delete_reports() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN
		UPDATE database_instances SET status = 'PENDING_DELETION', deletion_due_at = now() + interval '7 days' WHERE project_id = 'p-reports'; RETURN NEW; END $$`)
	w.exec(`CREATE TRIGGER delete_reports AFTER UPDATE ON database_instances FOR EACH ROW WHEN (NEW.project_id <> 'p-reports') EXECUTE FUNCTION delete_reports()`)
	res := w.handOver(staff, colleague)
	if res.Code != http.StatusConflict || !strings.Contains(res.Body.String(), "“reports”") {
		t.Fatalf("%d %s", res.Code, res.Body.String())
	}
	w.unchanged()
}

// The old-dated project cannot be written: nothing moves, the answer names it, and a retry finishes.
func TestStaffHandOver_AnOldDateThatCannotBeTakenBack(t *testing.T) {
	w := newHandOverWorld(t)
	w.stuck()
	w.oldDateOnRecord()
	w.exec(`CREATE FUNCTION refuse_back() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'disk full'; END $$`)
	w.exec(`CREATE TRIGGER refuse_back BEFORE UPDATE ON database_instances FOR EACH ROW EXECUTE FUNCTION refuse_back()`)
	res := w.handOver(staff, colleague)
	if res.Code != http.StatusConflict || !strings.Contains(res.Body.String(), "“billing”") || strings.Contains(res.Body.String(), "disk full") {
		t.Fatalf("%d %s", res.Code, res.Body.String())
	}
	w.unchanged()
	w.exec(`DROP TRIGGER refuse_back ON database_instances`)
	if res := w.handOver(staff, colleague); res.Code != http.StatusOK {
		t.Fatalf("retry: %d %s", res.Code, res.Body.String())
	}
	w.noneScheduled()
	w.handedOverAndDeleted()
}
