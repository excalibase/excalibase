package service

import (
	"context"
	"errors"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// EXC-946: the pause a deletion starts with is recorded before the project's apps stop, so a pause the store
// refuses (a database added beside the project's own) has stopped nothing.

const deletionPauseProject = "p1"

// refusingDeletionStore refuses recording a deletion on the project, as the store does once a sibling was added.
type refusingDeletionStore struct {
	storage.InstanceStore
}

func (s refusingDeletionStore) refuse(inst *domain.DatabaseInstance) error {
	if inst.PauseReason == PauseReasonDeletion {
		return &storage.AppsNamespaceHeldError{ProjectID: inst.ProjectID, HeldBy: "p2"}
	}
	return nil
}

func (s refusingDeletionStore) Update(inst *domain.DatabaseInstance) error {
	if err := s.refuse(inst); err != nil {
		return err
	}
	return s.InstanceStore.Update(inst)
}

func (s refusingDeletionStore) UpdateIfStatus(inst *domain.DatabaseInstance, expected string) error {
	if err := s.refuse(inst); err != nil {
		return err
	}
	return s.InstanceStore.UpdateIfStatus(inst, expected)
}

// appsStop records what the row read when the apps were stopped.
type appsStop struct {
	store        storage.InstanceStore
	backups      *fakeBackupTrigger
	err          error
	statuses     []string
	reasons      []string
	backupsAtRun []int
}

func (a *appsStop) stop(context.Context) error {
	row, _ := a.store.FindByProjectID(deletionPauseProject)
	a.statuses = append(a.statuses, row.Status)
	a.reasons = append(a.reasons, row.PauseReason)
	a.backupsAtRun = append(a.backupsAtRun, a.backups.calls)
	return a.err
}

func deletionPauseTest(t *testing.T, status, reason string) (*PauseService, storage.InstanceStore, *fakePauser, *appsStop) {
	t.Helper()
	svc, store, pauser, bk := setupPauseTest(t)
	if err := store.Create(&domain.DatabaseInstance{ProjectID: deletionPauseProject, OrgID: "o", Status: status, PauseReason: reason,
		DeploymentMode: domain.ModeDocker, Tier: domain.Free, Namespace: "container-p1"}); err != nil {
		t.Fatal(err)
	}
	svc.SetBackgroundRunner(func(run func()) { run() })
	return svc, store, pauser, &appsStop{store: store, backups: bk}
}

func requireRow(t *testing.T, store storage.InstanceStore, status, reason string) {
	t.Helper()
	row, _ := store.FindByProjectID(deletionPauseProject)
	if row.Status != status || row.PauseReason != reason {
		t.Fatalf("row %s (reason %q), want %s (reason %q)", row.Status, row.PauseReason, status, reason)
	}
}

func TestPauseForDeletionStopsTheAppsOnceThePauseIsRecordedAndBeforeTheBackup(t *testing.T) {
	svc, store, pauser, apps := deletionPauseTest(t, "ACTIVE", "")

	if err := svc.PauseForDeletion(context.Background(), deletionPauseProject, apps.stop); err != nil {
		t.Fatalf("PauseForDeletion: %v", err)
	}

	if len(apps.statuses) != 1 || apps.statuses[0] != string(domain.StatusPausing) || apps.reasons[0] != PauseReasonDeletion {
		t.Fatalf("apps stopped at %v (reasons %v), want once, with the deletion's pause recorded", apps.statuses, apps.reasons)
	}
	if apps.backupsAtRun[0] != 0 {
		t.Fatalf("the apps stopped after %d backups, want before the backup", apps.backupsAtRun[0])
	}
	if pauser.pauseCalls != 1 {
		t.Fatalf("database paused %d times, want once", pauser.pauseCalls)
	}
	requireRow(t, store, string(domain.StatusPaused), PauseReasonDeletion)
}

func TestPauseForDeletionWhoseAppsCannotStopPutsTheRowBack(t *testing.T) {
	cases := map[string]struct{ status, reason string }{
		"running":                  {"ACTIVE", ""},
		"left pausing for another": {string(domain.StatusPausing), domain.PauseReasonIdle7Days},
		"paused for another":       {string(domain.StatusPaused), domain.PauseReasonIdle7Days},
	}
	for name, before := range cases {
		t.Run(name, func(t *testing.T) {
			svc, store, pauser, apps := deletionPauseTest(t, before.status, before.reason)
			apps.err = errors.New("pods still running")

			err := svc.PauseForDeletion(context.Background(), deletionPauseProject, apps.stop)

			if !errors.Is(err, apps.err) {
				t.Fatalf("got %v, want the apps' stop failure", err)
			}
			if pauser.pauseCalls != 0 || apps.backups.calls != 0 {
				t.Fatalf("database paused %d times after %d backups, want nothing", pauser.pauseCalls, apps.backups.calls)
			}
			requireRow(t, store, before.status, before.reason)
		})
	}
}

func TestPauseForDeletionOfAPausedProjectRecordsTheDeletionBeforeTheAppsStop(t *testing.T) {
	svc, store, pauser, apps := deletionPauseTest(t, string(domain.StatusPaused), domain.PauseReasonIdle7Days)

	if err := svc.PauseForDeletion(context.Background(), deletionPauseProject, apps.stop); err != nil {
		t.Fatalf("PauseForDeletion: %v", err)
	}

	if len(apps.reasons) != 1 || apps.reasons[0] != PauseReasonDeletion || apps.statuses[0] != string(domain.StatusPaused) {
		t.Fatalf("apps stopped at %v (reasons %v), want once, with the deletion recorded", apps.statuses, apps.reasons)
	}
	if pauser.pauseCalls != 0 || apps.backups.calls != 0 {
		t.Fatalf("a paused database was paused %d times after %d backups", pauser.pauseCalls, apps.backups.calls)
	}
	requireRow(t, store, string(domain.StatusPaused), PauseReasonDeletion)
}

func TestPauseForDeletionThatTheStoreRefusesStopsNothing(t *testing.T) {
	for _, before := range []string{"ACTIVE", string(domain.StatusPaused)} {
		t.Run(before, func(t *testing.T) {
			svc, store, pauser, apps := deletionPauseTest(t, before, "")
			svc.instances = refusingDeletionStore{InstanceStore: store}

			err := svc.PauseForDeletion(context.Background(), deletionPauseProject, apps.stop)
			_, startErr := svc.StartPauseForDeletion(context.Background(), deletionPauseProject, apps.stop, nil)

			var held *storage.AppsNamespaceHeldError
			if !errors.As(err, &held) || !errors.As(startErr, &held) {
				t.Fatalf("got %v and %v, want both refused for the sibling", err, startErr)
			}
			if len(apps.statuses) != 0 || pauser.pauseCalls != 0 {
				t.Fatalf("apps stopped %d times and the database paused %d times by a refused pause", len(apps.statuses), pauser.pauseCalls)
			}
			requireRow(t, store, before, "")
		})
	}
}

func TestStartPauseForDeletionStopsTheAppsBeforeItAnswers(t *testing.T) {
	svc, store, _, apps := deletionPauseTest(t, "ACTIVE", "")
	var ran []func()
	svc.SetBackgroundRunner(func(run func()) { ran = append(ran, run) })

	started, err := svc.StartPauseForDeletion(context.Background(), deletionPauseProject, apps.stop, nil)

	if err != nil || !started {
		t.Fatalf("StartPauseForDeletion: %v %v", started, err)
	}
	if len(apps.statuses) != 1 || apps.statuses[0] != string(domain.StatusPausing) {
		t.Fatalf("apps stopped at %v when the pause was answered, want once, while PAUSING", apps.statuses)
	}
	requireRow(t, store, string(domain.StatusPausing), PauseReasonDeletion)
	for _, run := range ran {
		run()
	}
	requireRow(t, store, string(domain.StatusPaused), PauseReasonDeletion)
}

// The put-back is a write from the recorded status: a row another writer moved on meanwhile is left as it is.
func TestPauseForDeletionPutBackDoesNotOverwriteAConcurrentChange(t *testing.T) {
	for _, before := range []string{"ACTIVE", string(domain.StatusPaused)} {
		t.Run(before, func(t *testing.T) {
			svc, store, _, _ := deletionPauseTest(t, before, domain.PauseReasonIdle7Days)
			stopErr := errors.New("pods still running")
			moveOn := func(context.Context) error {
				row, _ := store.FindByProjectID(deletionPauseProject)
				moved := *row
				moved.Status = string(domain.StatusResuming)
				moved.PauseReason = domain.PauseReasonManual
				if err := store.Update(&moved); err != nil {
					t.Fatal(err)
				}
				return stopErr
			}

			err := svc.PauseForDeletion(context.Background(), deletionPauseProject, moveOn)

			if !errors.Is(err, stopErr) || !errors.Is(err, storage.ErrProjectStatusChanged) {
				t.Fatalf("got %v, want the stop failure and the refused put-back", err)
			}
			requireRow(t, store, string(domain.StatusResuming), domain.PauseReasonManual)
		})
	}
}
