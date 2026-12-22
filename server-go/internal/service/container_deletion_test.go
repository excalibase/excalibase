package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
)

// EXC-1085: a native container scheduled for deletion with no database row was in no sweep.

type containerSweepRig struct {
	svc        *ProvisioningService
	containers *fakestore.Projects
	now        time.Time
}

func newContainerSweepRig(t *testing.T) *containerSweepRig {
	t.Helper()
	svc, _, _ := setupProvisioningTest(t)
	rig := &containerSweepRig{svc: svc, containers: fakestore.NewProjects(), now: time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)}
	svc.SetContainerStore(rig.containers)
	svc.SetDeletionClock(func() time.Time { return rig.now })
	return rig
}

func (r *containerSweepRig) addPending(t *testing.T, due time.Time) string {
	t.Helper()
	project := &domain.Project{OrgID: "org-1", OwnerID: "u1", Name: "Gone", Namespace: "ns", Status: domain.ProjectPendingDeletion, DeletionDueAt: &due}
	if err := r.containers.WithV2Writer(context.Background(), func(w storage.ProjectWriter) error {
		return w.CreateProject(context.Background(), project)
	}); err != nil {
		t.Fatal(err)
	}
	return project.ID
}

func (r *containerSweepRig) exists(id string) bool {
	_, err := r.containers.FindProject(context.Background(), id)
	return err == nil
}

func TestDueSweepRemovesAnEmptyNativeContainerPastItsDate(t *testing.T) {
	rig := newContainerSweepRig(t)
	id := rig.addPending(t, rig.now.Add(-time.Hour))
	report := rig.svc.RunDueDeletions(context.Background())
	if len(report.Deleted) != 1 || report.Deleted[0] != id || rig.exists(id) {
		t.Fatalf("report = %+v, exists=%v; the due empty container must go", report, rig.exists(id))
	}
}

func TestDueSweepKeepsAContainerInsideItsGrace(t *testing.T) {
	rig := newContainerSweepRig(t)
	id := rig.addPending(t, rig.now.Add(time.Hour))
	report := rig.svc.RunDueDeletions(context.Background())
	if len(report.Deleted) != 0 || !rig.exists(id) {
		t.Fatalf("report = %+v; a container still inside its grace stays", report)
	}
}

func TestDueSweepKeepsAnActiveContainer(t *testing.T) {
	rig := newContainerSweepRig(t)
	id := rig.addPending(t, rig.now.Add(-time.Hour))
	if err := rig.containers.WithV2Writer(context.Background(), func(w storage.ProjectWriter) error {
		restored := &domain.Project{ID: id, OrgID: "org-1", OwnerID: "u1", Name: "Gone", Namespace: "ns", Status: domain.ProjectActive}
		return w.UpdateProject(context.Background(), restored)
	}); err != nil {
		t.Fatal(err)
	}
	if report := rig.svc.RunDueDeletions(context.Background()); len(report.Deleted) != 0 || !rig.exists(id) {
		t.Fatalf("report = %+v; a restored container stays", report)
	}
}

// heldContainers answers that every due container is still held by an app or site.
type heldContainers struct{ *fakestore.Projects }

func (heldContainers) RemoveDueContainer(context.Context, string, time.Time, storage.BackupChoice) (bool, error) {
	return false, storage.ErrContainerNotEmpty
}

func TestDueSweepReportsAHeldContainerAsWaitingNotFailed(t *testing.T) {
	rig := newContainerSweepRig(t)
	id := rig.addPending(t, rig.now.Add(-time.Hour))
	rig.svc.SetContainerStore(heldContainers{rig.containers})
	report := rig.svc.RunDueDeletions(context.Background())
	if len(report.Failed) != 0 || len(report.Deleted) != 0 || !rig.exists(id) {
		t.Fatalf("report = %+v; a held container waits: neither deleted nor failed", report)
	}
}

type failingDue struct{ *fakestore.Projects }

func (failingDue) RemoveDueContainer(context.Context, string, time.Time, storage.BackupChoice) (bool, error) {
	return false, errors.New("boom")
}

func TestDueSweepReportsAFailedRemoval(t *testing.T) {
	rig := newContainerSweepRig(t)
	id := rig.addPending(t, rig.now.Add(-time.Hour))
	rig.svc.SetContainerStore(failingDue{rig.containers})
	report := rig.svc.RunDueDeletions(context.Background())
	if len(report.Failed) != 1 || report.Failed[0] != id {
		t.Fatalf("report = %+v; a failed removal is reported for the next pass", report)
	}
}

func TestRemoveEmptyContainerKeepsBackupsByDefaultAndPurgesOnRequest(t *testing.T) {
	rig := newContainerSweepRig(t)
	kept := rig.addPending(t, rig.now)
	purged := rig.addPending(t, rig.now)
	rig.containers.HoldBackups(kept)
	rig.containers.HoldBackups(purged)
	if err := rig.svc.RemoveEmptyContainer(context.Background(), kept, storage.KeepBackups); err != nil {
		t.Fatal(err)
	}
	if err := rig.svc.RemoveEmptyContainer(context.Background(), purged, storage.DeleteBackups); err != nil {
		t.Fatal(err)
	}
	if choice, ok := rig.containers.RetainedChoice(kept); !ok || choice != storage.KeepBackups {
		t.Fatalf("kept: choice=%v ok=%v", choice, ok)
	}
	if choice, ok := rig.containers.RetainedChoice(purged); !ok || choice != storage.DeleteBackups {
		t.Fatalf("purged: choice=%v ok=%v", choice, ok)
	}
}

func TestDueSweepKeepsTheBackupsOfTheContainerItRemoves(t *testing.T) {
	rig := newContainerSweepRig(t)
	id := rig.addPending(t, rig.now.Add(-time.Hour))
	rig.containers.HoldBackups(id)
	rig.svc.RunDueDeletions(context.Background())
	if choice, ok := rig.containers.RetainedChoice(id); !ok || choice != storage.KeepBackups {
		t.Fatalf("choice=%v ok=%v; the sweep holds backups for the retention period, never purges them", choice, ok)
	}
}
