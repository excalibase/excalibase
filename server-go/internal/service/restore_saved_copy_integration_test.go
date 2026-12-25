//go:build integration || live

package service

import (
	"context"
	"errors"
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
	held := stopProjectWithABackup(ctx, t, world, run)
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

// requireStoppedProjectIsClosed restores a stopped project whose database
// still runs: nothing is acknowledged between its copy and its replace, and a
// restore that is refused leaves it taking writes.
func requireStoppedProjectIsClosed(ctx context.Context, t *testing.T, world *inPlaceWorld, restorer *InPlaceRestore, run restoreRun) {
	t.Helper()
	held := stopProjectWithABackup(ctx, t, world, run)
	request := domain.RestoreRequest{Mode: domain.RestoreModeInPlace, ConfirmReplace: true, TargetProjectID: run.project.ProjectID, BackupID: held}
	writable := func(id int) error { return run.insert(run.container(), id) }

	refused := keepingParts(&copyRefused{run.cluster}, run.cluster)
	if err := restorer.Restore(ctx, refused, run.project.ProjectID, request); err == nil {
		t.Fatal("a restore whose copy failed should have failed")
	}
	if err := writable(710001); err != nil {
		t.Errorf("the stopped database takes no writes after the refusal: %v", err)
	}

	stopProject(t, world, run, held)
	var between []int
	late := &writeBeforeReplace{InPlaceCluster: run.cluster, write: func() {
		for id := 720001; id <= 720000+rowsAfterTheStop; id++ {
			if writable(id) == nil {
				between = append(between, id)
			}
		}
	}}
	if err := restorer.Restore(ctx, keepingParts(late, run.cluster), run.project.ProjectID, request); err != nil {
		t.Fatalf("restore of the stopped project: %v", err)
	}
	t.Logf("stopped project: %d of %d rows were acknowledged between the copy and the replace", len(between), rowsAfterTheStop)
	if len(between) != 0 {
		t.Errorf("%d rows were acknowledged after the copy, and are in neither it nor the database", len(between))
	}
	requireWritesOpen(t, world, run)
}

// writeBeforeReplace writes as the customer once the copy is taken.
type writeBeforeReplace struct {
	InPlaceCluster
	write func()
}

func (w *writeBeforeReplace) ReplaceDatabase(ctx context.Context, inst *domain.DatabaseInstance, target map[string]interface{}) error {
	w.write()
	return w.InPlaceCluster.ReplaceDatabase(ctx, inst, target)
}

type copyRefused struct{ InPlaceCluster }

func (c *copyRefused) TakeSafetyBackup(context.Context, *domain.DatabaseInstance) (string, error) {
	return "", errors.New("the copy is refused")
}

// keepingParts is wrapper with the optional parts of the adapter it wraps.
func keepingParts(wrapper, adapter InPlaceCluster) InPlaceCluster {
	if parts, ok := adapter.(hostParts); ok {
		return struct {
			InPlaceCluster
			hostParts
		}{wrapper, parts}
	}
	if identifier, ok := adapter.(DatabaseIdentifier); ok {
		return struct {
			InPlaceCluster
			DatabaseIdentifier
		}{wrapper, identifier}
	}
	return wrapper
}

func stopProjectWithABackup(ctx context.Context, t *testing.T, world *inPlaceWorld, run restoreRun) string {
	t.Helper()
	held := namedBeforeTheStop(ctx, t, run, projectOf(t, world, run))
	stopProject(t, world, run, held)
	return held
}

// stopProject leaves the project as a restore that died does.
func stopProject(t *testing.T, world *inPlaceWorld, run restoreRun, held string) {
	t.Helper()
	row := projectOf(t, world, run)
	row.Status, row.CurrentStep = string(domain.StatusRestoring), domain.RestoreStepRestoreStopped
	row.FailureReason, row.RollbackLog = fmt.Sprintf(RestoreHeldFormat, held)+RestoreLaterRowsReason, ""
	if err := world.instances.Update(row); err != nil {
		t.Fatal(err)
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
