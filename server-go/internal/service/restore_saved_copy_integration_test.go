//go:build integration || live

package service

import (
	"context"
	"fmt"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// EXC-1286: the backup a restore names with a stopped project holds the rows
// its database took after the backup the page named before.

const rowsAfterTheStop = 5

// requireSavedCopyHoldsLaterRows leaves the project as a restore that died
// does, writes rows into its database, restores it and opens the saved copy.
func requireSavedCopyHoldsLaterRows(ctx context.Context, t *testing.T, world *inPlaceWorld, restorer *InPlaceRestore, run restoreRun) {
	t.Helper()
	row := projectOf(t, world, run)
	held := namedBeforeTheStop(ctx, t, run, row)
	row.Status, row.CurrentStep = string(domain.StatusRestoring), domain.RestoreStepRestoreStopped
	row.FailureReason, row.RollbackLog = fmt.Sprintf(RestoreHeldFormat, held)+RestoreLaterRowsReason, ""
	if err := world.instances.Update(row); err != nil {
		t.Fatal(err)
	}
	var later []int
	for id := 700001; id <= 700000+rowsAfterTheStop; id++ {
		if err := run.insert(run.container(), id); err != nil {
			t.Fatalf("write a row after the stop: %v", err)
		}
		later = append(later, id)
	}
	request := domain.RestoreRequest{Mode: domain.RestoreModeInPlace, ConfirmReplace: true, TargetProjectID: run.project.ProjectID, BackupID: held}

	if err := restorer.Restore(ctx, run.cluster, run.project.ProjectID, request); err != nil {
		t.Fatalf("restore of the stopped project: %v", err)
	}

	saved := SavedCopies(projectOf(t, world, run).RollbackLog)
	if len(saved) != 1 {
		t.Fatalf("saved copies = %v", saved)
	}
	after := missing(later, run.stored(run.container()))
	lost := missing(later, run.stored(run.openCopy(ctx, projectOf(t, world, run), saved[0].BackupID)))
	t.Logf("%d rows written after the stop: %d not in the restored database, %d not in the saved copy %s",
		len(later), after, lost, saved[0].BackupID)
	if after != len(later) || lost != 0 {
		t.Errorf("rows gone from the database %d, from the saved copy %d", after, lost)
	}
}

// namedBeforeTheStop is a backup taken now, before the later rows.
func namedBeforeTheStop(ctx context.Context, t *testing.T, run restoreRun, row *domain.DatabaseInstance) string {
	t.Helper()
	id, err := run.cluster.TakeSafetyBackup(ctx, row)
	if err != nil {
		t.Fatalf("take the backup the page names: %v", err)
	}
	return id
}

func projectOf(t *testing.T, world *inPlaceWorld, run restoreRun) *domain.DatabaseInstance {
	t.Helper()
	row, err := world.instances.FindByProjectID(run.project.ProjectID)
	if err != nil || row == nil {
		t.Fatalf("read the project: %v", err)
	}
	return row
}
