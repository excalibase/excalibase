//go:build integration

package accountdelete_test

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/accountdelete"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// EXC-1134: everything is gone by day 20 from the customer's request. The copies a teardown keeps for 13 days end
// at day 20 at the latest, whenever the teardown of an account deletion runs (owner decision).

// copiesKept is what the teardown of the account's project records, both kinds, before its rows go.
func (w *world) copiesKept() {
	w.t.Helper()
	if err := w.pg.HoldServiceFiles(context.Background(), storage.HeldServiceBackupStart{ID: "bk-1", ContainerID: w.containerOf("prj-a"),
		ServiceID: "prj-a", Kind: "database", Type: "MANUAL", Location: "files/prj-a"}); err != nil {
		w.t.Fatal(err)
	}
	now := time.Now().UTC()
	if err := w.pg.RecordRetainedBackups(storage.RetainedBackup{ProjectID: "prj-a", OrgID: orgSolo, DeploymentMode: domain.ModeK8s,
		DeletedAt: now, PurgeAfter: now.Add(13 * 24 * time.Hour)}); err != nil {
		w.t.Fatal(err)
	}
}

func (w *world) containerOf(project string) string {
	w.t.Helper()
	var id string
	if err := w.db.QueryRow(`SELECT container_id FROM database_instances WHERE project_id = $1`, project).Scan(&id); err != nil {
		w.t.Fatal(err)
	}
	return id
}

// keptFor asserts both copies end that many days from now.
func (w *world) keptFor(days int) {
	w.t.Helper()
	const keptUntilSQL = `SELECT count(*) FROM (SELECT purge_after AS until FROM retained_backups UNION ALL SELECT retained_until FROM retained_service_backups) kept
		WHERE abs(extract(epoch FROM kept.until - (now() + make_interval(days => $1)))) < 600`
	if n := w.count(keptUntilSQL, days); n != 2 {
		w.t.Fatalf("%d of 2 copies end in %d days", n, days)
	}
}

func TestRetained_AStaffTakeoverKeepsCopiesNoLongerThanDay20(t *testing.T) {
	for name, tc := range map[string]struct{ day, keptDays int }{
		"day 3: the 13 days end first": {3, 13},
		"day 8: day 20 ends first":     {8, 12},
		"day 19: day 20 ends first":    {19, 1},
	} {
		t.Run(name, func(t *testing.T) {
			w := suspendedOnDay(t, tc.day)
			if _, err := w.store.RequestDeletion(context.Background(), staffRequest()); err != nil {
				t.Fatal(err)
			}
			w.copiesKept()
			w.keptFor(tc.keptDays)
		})
	}
}

func TestRetained_ALiftOnDay15StillEndsOnDay20(t *testing.T) {
	w := suspendedOnDay(t, 15)
	w.lift()
	w.copiesKept()
	w.keptFor(5)
}

func TestRetained_ANormalDeletionKeeps13Days(t *testing.T) {
	w := askedThenSuspended(t)
	w.lift()
	w.askedDaysAgo(7)
	w.copiesKept()
	w.keptFor(13)
}

// A project deleted by itself, and one a staff deletion nobody asked for takes down, keep their 13 days.
func TestRetained_WithoutACustomerDeletionCopiesKeep13Days(t *testing.T) {
	w := newWorld(t)
	w.user(alice, "user")
	w.org(orgSolo, alice, nil)
	w.project("prj-a", orgSolo)
	w.copiesKept()
	w.keptFor(13)
	if _, err := w.store.RequestDeletion(context.Background(), staffRequest()); err != nil {
		t.Fatal(err)
	}
	w.askedDaysAgo(19)
	w.exec(`DELETE FROM retained_service_backups`)
	w.copiesKept()
	w.keptFor(13)
}

type recordingDeleter struct{ listed []string }

func (d *recordingDeleter) ListKeys(_ context.Context, _, prefix, _ string, _ int32) ([]string, string, error) {
	d.listed = append(d.listed, prefix)
	return nil, "", nil
}

func (d *recordingDeleter) DeleteKeys(context.Context, string, []string) error { return nil }

// The capped record is what the sweep acts on: at day 20, not before, the store is asked to delete the backups.
func TestRetained_OnDay20TheSweepAsksForTheBackupsToBeDeleted(t *testing.T) {
	w := suspendedOnDay(t, 19)
	if _, err := w.store.RequestDeletion(context.Background(), staffRequest()); err != nil {
		t.Fatal(err)
	}
	w.copiesKept()
	deleter, clock := &recordingDeleter{}, time.Now()
	svc := service.NewProvisioningService(w.pg, nil, nil)
	svc.SetRetainedBackupStore(w.pg)
	svc.SetDeletionClock(func() time.Time { return clock })
	svc.SetBackupPurger(service.NewBackupPurger(service.StaticBackupStorage(&domain.S3Credentials{Bucket: "b"}), "backups/",
		func(context.Context, *domain.S3Credentials) (service.ObjectDeleter, error) { return deleter, nil }))

	if report := svc.PurgeDueRetainedBackups(context.Background()); len(report.Purged) != 0 || len(deleter.listed) != 0 {
		t.Fatalf("purged before day 20: %+v", report)
	}
	clock = clock.Add(25 * time.Hour)
	report := svc.PurgeDueRetainedBackups(context.Background())
	asked := slices.ContainsFunc(deleter.listed, func(prefix string) bool { return strings.Contains(prefix, "prj-a") })
	if !slices.Contains(report.Purged, "prj-a") || !asked {
		t.Fatalf("report %+v, asked %v", report, deleter.listed)
	}
}

// Staff deleting somebody who already chose "delete now" does not give the projects a new wait.
func TestHeld_AStaffTakeoverKeepsDeleteNow(t *testing.T) {
	w := askedThenSuspended(t)
	w.exec(`UPDATE account_deletions SET delete_now = true, cancel_hash = NULL`)
	revoked, err := w.store.RequestDeletion(context.Background(), staffRequest())
	if err != nil || !revoked.DeleteNow {
		t.Fatalf("%+v %v", revoked, err)
	}
	if w.count(`SELECT count(*) FROM account_deletions WHERE delete_now`) != 1 {
		t.Fatal("delete now was turned off")
	}
}

// allCopiesKept adds the third kind, a service's backup taken at its removal, to the other two.
func (w *world) allCopiesKept() {
	w.t.Helper()
	w.copiesKept()
	if err := w.pg.BeginHeldServiceBackup(context.Background(), storage.HeldServiceBackupStart{ID: "bk-2", ContainerID: w.containerOf("prj-a"),
		ServiceID: "prj-a", Kind: "database", Type: "MANUAL", Location: "s3://b/bk-2"}); err != nil {
		w.t.Fatal(err)
	}
}

// An organisation somebody else is in is not the account's alone, so nothing of it ends early.
func TestRetained_AnOrgWithAnotherMemberKeepsItsCopies13Days(t *testing.T) {
	const threeCopies = `SELECT count(*) FROM (SELECT purge_after AS until FROM retained_backups UNION ALL SELECT retained_until FROM retained_service_backups) kept
		WHERE abs(extract(epoch FROM kept.until - (now() + make_interval(days => $1)))) < 600`
	w := askedThenSuspended(t)
	w.askedDaysAgo(30)
	w.user(bob, "user")
	w.exec(`INSERT INTO org_members (org_id, user_id, role) VALUES ($1, $2, 'member')`, orgSolo, bob)
	w.allCopiesKept()
	if n := w.count(threeCopies, 13); n != 3 {
		t.Fatalf("%d of 3 copies keep 13 days with a second member", n)
	}
	w.exec(`DELETE FROM org_members WHERE user_id = $1`, bob)
	w.exec(`DELETE FROM retained_service_backups`)
	w.allCopiesKept()
	if n := w.count(threeCopies, -10); n != 3 {
		t.Fatalf("%d of 3 copies end on day 20 of the request with the owner alone", n)
	}
}

// A cancel takes the deletion back, so what it had shortened gets its own date again.
func TestRetained_ACancelAfterTheGraceGivesTheCopiesTheirDateBack(t *testing.T) {
	w := suspendedOnDay(t, 10)
	w.lift()
	w.copiesKept()
	w.keptFor(10)
	if _, err := w.store.CancelDeletion(context.Background(), accountdelete.HashToken("cancel-token"), baseTime); err != nil {
		t.Fatalf("cancel: %v", err)
	}
	w.keptFor(13)
}
