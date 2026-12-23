package service

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// EXC-1166: a project turns ACTIVE and gets its database in one write. Before, it read ACTIVE first and was
// recorded as having a database second, so a failure or a stop between the two left an ACTIVE project whose
// built database nothing recorded.

// watchingStore looks at the row after every write that can activate an added database, and can fail or
// hold the one that records it.
type watchingStore struct {
	*storage.FileSystemStore
	builtButUnrecorded bool
	recordErr          error
	stopAt             chan struct{}
}

func (w *watchingStore) look(projectID string) {
	row, err := w.FindByProjectID(projectID)
	if err == nil && row != nil && row.Status == string(domain.StatusActive) && row.NoDatabase && row.Host != "" {
		w.builtButUnrecorded = true
	}
}

// intercept is the write that records the database: a stopped process never returns from it.
func (w *watchingStore) intercept() error {
	if w.stopAt != nil {
		close(w.stopAt)
		select {}
	}
	return w.recordErr
}

func (w *watchingStore) UpdateIfStatus(inst *domain.DatabaseInstance, expected string) error {
	err := w.FileSystemStore.UpdateIfStatus(inst, expected)
	w.look(inst.ProjectID)
	return err
}

func (w *watchingStore) ActivateAddedDatabase(inst *domain.DatabaseInstance, expected string) error {
	if err := w.intercept(); err != nil {
		return err
	}
	err := w.FileSystemStore.ActivateAddedDatabase(inst, expected)
	w.look(inst.ProjectID)
	return err
}

func watchedAdd(t *testing.T) (*ProvisioningService, *watchingStore, *createFixture, string) {
	t.Helper()
	svc, files, mock := setupProvisioningTest(t)
	f := wireCreateFixture(svc, files, mock)
	svc.SetBackgroundRunner(func(run func()) { run() })
	created := createWithoutDatabase(t, svc)
	watched := &watchingStore{FileSystemStore: files}
	svc.store = watched
	return svc, watched, f, created.ProjectID
}

func TestAnAddNeverReadsActiveWithABuiltDatabaseItHasNotRecorded(t *testing.T) {
	svc, store, _, id := watchedAdd(t)

	if _, err := svc.AddDatabase(context.Background(), id, addPostgres()); err != nil {
		t.Fatalf("AddDatabase: %v", err)
	}

	row, _ := store.FindByProjectID(id)
	if store.builtButUnrecorded || row.NoDatabase || row.Status != string(domain.StatusActive) {
		t.Fatalf("between=%v row=%+v; want ACTIVE and its database in one write", store.builtButUnrecorded, row)
	}
}

func TestAnAddWhoseRecordingFailsIsRolledBackToNoDatabase(t *testing.T) {
	svc, store, _, id := watchedAdd(t)
	store.recordErr = errors.New("store down")

	if _, err := svc.AddDatabase(context.Background(), id, addPostgres()); err != nil {
		t.Fatalf("AddDatabase: %v", err)
	}

	row, _ := store.FindByProjectID(id)
	if store.builtButUnrecorded || row.Status != string(domain.StatusActive) || !row.NoDatabase ||
		row.Host != "" || row.FailureReason == "" {
		t.Fatalf("between=%v row=%+v; want ACTIVE without a database and the failure named", store.builtButUnrecorded, row)
	}
}

func TestAnAddStoppedBeforeItsRecordingIsRecoveredByTheNextPod(t *testing.T) {
	svc, store, f, id := watchedAdd(t)
	store.stopAt = make(chan struct{})
	go func() { _, _ = svc.AddDatabase(context.Background(), id, addPostgres()) }()
	<-store.stopAt
	stopped, _ := store.FindByProjectID(id)
	f.claims.die(id)
	store.stopAt = nil

	recovered := f.otherPod().RecoverInterruptedDatabaseAdds(context.Background())

	row, _ := store.FindByProjectID(id)
	if stopped.Status != string(domain.StatusProvisioning) || len(recovered) != 1 ||
		row.Status != string(domain.StatusActive) || !row.NoDatabase || !strings.HasPrefix(row.FailureReason, AddInterruptedReason) {
		t.Fatalf("stopped at %s; recovered=%v row=%+v", stopped.Status, recovered, row)
	}
}

// A deploy can stop the pod that held an add after the new pod's first look.
func TestTheRecoveryLoopSettlesAnAddWhosePodDied(t *testing.T) {
	svc, files, mock := setupProvisioningTest(t)
	f := wireCreateFixture(svc, files, mock)
	svc.SetBackgroundRunner(func(run func()) { run() })
	created := createWithoutDatabase(t, svc)
	svc.SetBackgroundRunner(func(run func()) { f.builds = append(f.builds, run) })
	if _, err := svc.AddDatabaseInBackground(context.Background(), created.ProjectID, addPostgres()); err != nil {
		t.Fatalf("AddDatabaseInBackground: %v", err)
	}
	onePass, stop := context.WithCancel(context.Background())
	stop()

	f.otherPod().RunContainerAddRecovery(onePass, time.Hour)
	alive, _ := files.FindByProjectID(created.ProjectID)
	f.claims.die(created.ProjectID)
	f.otherPod().RunContainerAddRecovery(onePass, time.Hour)

	row, _ := files.FindByProjectID(created.ProjectID)
	if alive.Status != string(domain.StatusProvisioning) {
		t.Fatalf("a live add was taken from its pod: %s", alive.Status)
	}
	if row.Status != string(domain.StatusActive) || !row.NoDatabase || !strings.HasPrefix(row.FailureReason, AddInterruptedReason) {
		t.Fatalf("row %+v; want the dead add settled", row)
	}
}

// A dead add whose database cannot be removed yet keeps its status, so a later pass tries again.
func TestARecoveryThatCannotRemoveTheDatabaseLeavesTheAddForTheNextPass(t *testing.T) {
	svc, files, mock := setupProvisioningTest(t)
	f := wireCreateFixture(svc, files, mock)
	svc.SetBackgroundRunner(func(run func()) { run() })
	created := createWithoutDatabase(t, svc)
	svc.SetBackgroundRunner(func(run func()) { f.builds = append(f.builds, run) })
	if _, err := svc.AddDatabaseInBackground(context.Background(), created.ProjectID, addPostgres()); err != nil {
		t.Fatalf("AddDatabaseInBackground: %v", err)
	}
	f.claims.die(created.ProjectID)
	pod := f.otherPod()
	pod.factory = provisioner.NewFactory()

	recovered := pod.RecoverInterruptedDatabaseAdds(context.Background())

	row, _ := files.FindByProjectID(created.ProjectID)
	if len(recovered) != 0 || row.Status != string(domain.StatusProvisioning) {
		t.Fatalf("recovered=%v status=%s; want it left for the next pass", recovered, row.Status)
	}
}
