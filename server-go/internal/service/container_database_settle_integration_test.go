//go:build integration

package service

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/testutil/pgstore"
)

// EXC-943 against a real platform database: a failed add leaves the project as it was made, empty, with
// the reason on it, and the next add is admitted and answers the failure.
func TestFailedAddLeavesTheProjectEmptyOnARealPlatformDatabase(t *testing.T) {
	ctx := context.Background()
	pg := pgstore.New(t)
	svc, mock := containerServiceOn(t, pg)
	svc.SetBackupPurger(newTestPurger(newFakeObjectDeleter()))
	container := pgContainer(t, pg, "org1")
	mock.CRDError = errors.New("cluster rejected")

	failed, err := svc.AddContainerDatabase(ctx, container.ID, "user-caller", addRequestFor(svc, container.ID))
	if err != nil || failed.Status != rowFailed {
		t.Fatalf("a failed add: %+v %v", failed, err)
	}
	if row, _ := pg.FindByProjectID(failed.ProjectID); row != nil {
		t.Fatalf("the failed database's row is still there: %s", row.Status)
	}
	stored, err := pg.FindProject(ctx, container.ID)
	if err != nil || stored.Status != domain.ProjectActive || !stored.Native || stored.AddFailureAt == nil || !strings.Contains(stored.AddFailureReason, "cluster rejected") {
		t.Fatalf("the project: %+v %v, want it kept ACTIVE with the reason", stored, err)
	}
	if held, _ := pg.DatabasesInProject(ctx, container.ID); held != 0 {
		t.Fatalf("the project holds %d databases, want none", held)
	}
	if slots, _ := pg.CountOrgProjects("org1"); slots != 1 {
		t.Fatalf("org holds %d project slots, want the project's one", slots)
	}

	mock.CRDError = nil
	added, err := svc.AddContainerDatabase(ctx, container.ID, "user-caller", addRequestFor(svc, container.ID))
	if err != nil || added.Status != rowActive {
		t.Fatalf("the add made again: %+v %v", added, err)
	}
	row, _ := pg.FindByProjectID(added.ProjectID)
	if row == nil || row.OwnerID != "user-caller" {
		t.Fatalf("row %+v, want it recorded under the caller", row)
	}
	if stored, _ := pg.FindProject(ctx, container.ID); stored.AddFailureReason != "" || stored.AddFailureAt != nil {
		t.Fatalf("the project still shows the old failure: %+v", stored)
	}
}

// A build cut short by a restart is settled at the next start, on the store's own rows.
func TestInterruptedAddIsRecoveredOnARealPlatformDatabase(t *testing.T) {
	ctx := context.Background()
	pg := pgstore.New(t)
	svc, _ := containerServiceOn(t, pg)
	svc.SetBackupPurger(newTestPurger(newFakeObjectDeleter()))
	container := pgContainer(t, pg, "org1")
	var build func()
	svc.SetBackgroundRunner(func(run func()) { build = run })
	accepted, err := svc.AddContainerDatabaseInBackground(ctx, container.ID, "user-caller", addPostgres())
	if err != nil || build == nil {
		t.Fatalf("accept the add: %v", err)
	}
	// The process dies here: the build never runs, and a new process holds no lease.
	restarted, _ := containerServiceOn(t, pg)
	restarted.SetBackupPurger(newTestPurger(newFakeObjectDeleter()))

	recovered := restarted.RecoverInterruptedContainerAdds(ctx)
	if len(recovered) != 1 || recovered[0] != accepted.ProjectID {
		t.Fatalf("recovered %v, want %s", recovered, accepted.ProjectID)
	}
	if row, _ := pg.FindByProjectID(accepted.ProjectID); row != nil {
		t.Fatalf("the interrupted add's row is still there: %s", row.Status)
	}
	if stored, _ := pg.FindProject(ctx, container.ID); stored == nil || stored.AddFailureReason != AddInterruptedReason {
		t.Fatalf("the project: %+v, want the interruption named", stored)
	}
}
