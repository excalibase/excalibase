package service

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/dbscript"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
)

// EXC-1284: a segment the database never archives ends the wait at its limit. What was archived is shipped.
func TestDockerAdapterGivesUpOnASegmentThatIsNeverArchived(t *testing.T) {
	adapter, store, _, uploader, _ := setupDockerAdapter(t)
	adapter.walArchived = provisioner.NewPoller(time.Millisecond, 20*time.Millisecond)
	adapter.SetDockerClient(&fakeDockerClientForAdapter{walPending: 1, walArchive: map[string][]byte{segment: []byte("w")}})
	inst, _ := store.FindByProjectID("dk-1")
	if err := adapter.RefreshWALArchive(context.Background(), inst); !errors.Is(err, ErrWALNotArchived) {
		t.Fatalf("RefreshWALArchive = %v", err)
	}
	if len(uploader.objects) != 1 {
		t.Fatalf("shipped %d objects", len(uploader.objects))
	}
}

// closedAndArchivedAnswer is a database that closes its segment and has archived it.
func closedAndArchivedAnswer(stdin string) (string, bool) {
	switch {
	case strings.HasPrefix(stdin, switchWALSQL):
		return segment + "\n" + dbscript.Done + "\n", true
	case strings.Contains(stdin, "pg_ls_waldir"):
		return "0\n" + dbscript.Done + "\n", true
	}
	return "", false
}

// walFaults is the engine of a database that died, or that does not answer what it is asked about its WAL.
type walFaults struct {
	*fakeDockerClientForAdapter
	stopped            bool
	switchErr, readErr error
	recovering         string
}

func (f *walFaults) ContainerState(context.Context, string) (provisioner.ContainerState, error) {
	return provisioner.ContainerState{ID: "db", Found: true, Running: !f.stopped}, nil
}

func (f *walFaults) ExecInContainerStdin(ctx context.Context, id string, cmd []string, stdin string) (string, error) {
	if f.switchErr != nil && strings.HasPrefix(stdin, switchWALSQL) {
		return "", f.switchErr
	}
	if strings.Contains(stdin, "pg_is_in_recovery") {
		return f.recovering + "\n" + dbscript.Done + "\n", f.readErr
	}
	return f.fakeDockerClientForAdapter.ExecInContainerStdin(ctx, id, cmd, stdin)
}

func walFaultsSetUp(t *testing.T, faults *walFaults) (*DockerBackupAdapter, *domain.DatabaseInstance) {
	t.Helper()
	adapter, store, _, _, _ := setupDockerAdapter(t)
	adapter.walArchived = provisioner.NewPoller(time.Millisecond, 20*time.Millisecond)
	faults.fakeDockerClientForAdapter = &fakeDockerClientForAdapter{walArchive: map[string][]byte{segment: []byte("w")}}
	adapter.SetDockerClient(faults)
	inst, _ := store.FindByProjectID("dk-1")
	on := true
	inst.BackupEnabled = &on
	return adapter, inst
}

// A database that was copied and has died since still holds WAL no store has: it is not removed (EXC-1284).
func TestDockerAdapterDoesNotRemoveADatabaseThatDiedAfterItsCopy(t *testing.T) {
	faults := &walFaults{stopped: true}
	adapter, inst := walFaultsSetUp(t, faults)
	if _, err := adapter.retireContainer(context.Background(), faults, inst); !errors.Is(err, ErrWALNotArchived) {
		t.Fatalf("retireContainer = %v", err)
	}
	if len(faults.removed) != 0 {
		t.Fatalf("removed %v", faults.removed)
	}
	// One that never opened, and the way back after a failed restore, go on.
	if _, err := adapter.retireContainer(withExpendableLastWAL(context.Background()), faults, inst); err != nil {
		t.Fatalf("expendable: retireContainer = %v", err)
	}
	if len(faults.removed) == 0 {
		t.Fatal("expendable: nothing removed")
	}
}

// Only the database answering that it is in recovery says a segment it did not close holds nothing.
func TestDockerAdapterShipsTheLastWALOnlyOfADatabaseThatCanHaveNone(t *testing.T) {
	busy := errors.New("exec: engine busy")
	for name, c := range map[string]struct {
		faults     walFaults
		expendable bool
		refused    bool
	}{
		"in recovery":                 {faults: walFaults{switchErr: busy, recovering: "t"}},
		"not in recovery":             {faults: walFaults{switchErr: busy, recovering: "f"}, refused: true},
		"does not answer":             {faults: walFaults{switchErr: busy, readErr: busy}, refused: true},
		"expendable, does not answer": {faults: walFaults{switchErr: busy, readErr: busy}, expendable: true},
	} {
		t.Run(name, func(t *testing.T) {
			faults := c.faults
			adapter, inst := walFaultsSetUp(t, &faults)
			ctx := context.Background()
			if c.expendable {
				ctx = withExpendableLastWAL(ctx)
			}
			err := adapter.shipLastWAL(ctx, &faults, inst)
			if errors.Is(err, ErrWALNotArchived) != c.refused || (!c.refused && err != nil) {
				t.Fatalf("shipLastWAL = %v, want refused %v", err, c.refused)
			}
		})
	}
}

// The way back after a failed restore is not held up by a database that cannot archive.
func TestDockerAdapterGivesUpTheLastWALOfADatabaseOnTheWayBack(t *testing.T) {
	faults := &walFaults{}
	adapter, inst := walFaultsSetUp(t, faults)
	faults.walPending = 1
	if err := adapter.shipLastWAL(withExpendableLastWAL(context.Background()), faults, inst); err != nil {
		t.Fatalf("shipLastWAL = %v", err)
	}
}

// What the customer reads names the cause and the way that works.
func TestARestoreRefusedForUnstoredWALSaysSo(t *testing.T) {
	w, restorer := newInPlaceWorld(t, inPlaceProject())
	w.replaceErrs = []error{notReplaced(fmt.Errorf("ship: %w", ErrWALNotArchived))}
	err := restorer.Restore(context.Background(), w, "proj-a", restoreAt())
	var said *InPlaceRestoreError
	if !errors.As(err, &said) || said.Public != RestoreLastWALNotStored || !strings.Contains(said.Public, "new project") {
		t.Fatalf("got %v", err)
	}
}

// Only the database a restore copied, and replaces, holds WAL that must not be given up: the way back, and one
// that never opened, do not.
func TestARestoreSaysWhichDatabasesMayGiveUpTheirLastWAL(t *testing.T) {
	w, restorer := newInPlaceWorld(t, inPlaceProject())
	w.replaceErrs = []error{errors.New("recovered database never became ready")}
	_ = restorer.Restore(context.Background(), w, "proj-a", restoreAt())
	if !slices.Equal(w.expendable, []bool{false, true}) {
		t.Fatalf("the replace and the way back: %v", w.expendable)
	}
}

// A single host's database that cannot archive is told to staff: shipping what is archived succeeds all the same.
func TestHostPostgresWALSweepAlertsWhenTheDatabaseCannotArchive(t *testing.T) {
	adapter, store, _, _, _ := setupDockerAdapter(t)
	dc := &archiverFails{fakeDockerClientForAdapter: &fakeDockerClientForAdapter{walArchive: map[string][]byte{}}, answer: "t"}
	adapter.SetDockerClient(dc)
	on := true
	_ = store.Create(&domain.DatabaseInstance{ProjectID: "live", OrgID: "org", Namespace: "live", Status: "ACTIVE",
		DBType: domain.PostgreSQL, DeploymentMode: domain.ModeDocker, BackupEnabled: &on})
	now := time.Date(2026, 11, 19, 12, 0, 0, 0, time.UTC)
	alerts := NewAlertingService(t.TempDir())
	sweep := NewHostPostgresWALSweep(adapter, store, leadsAlways{})
	sweep.SetAlerts(alerts, &walNotifier{}, 30*time.Minute, func() time.Time { return now })
	sweep.Sweep(context.Background())
	now = now.Add(31 * time.Minute)
	sweep.Sweep(context.Background())
	if open := alerts.GetActiveAlerts(); len(open) != 1 || !strings.Contains(open[0].Message, "cannot archive") {
		t.Fatalf("open alerts = %+v", open)
	}
	dc.answer = "f"
	sweep.Sweep(context.Background())
	if open := alerts.GetActiveAlerts(); len(open) != 0 {
		t.Fatalf("still open: %+v", open)
	}
}

type archiverFails struct {
	*fakeDockerClientForAdapter
	answer string
}

func (f *archiverFails) ExecInContainerStdin(ctx context.Context, id string, cmd []string, stdin string) (string, error) {
	if strings.Contains(stdin, "pg_stat_archiver") {
		return f.answer + "\n" + dbscript.Done + "\n", nil
	}
	return f.fakeDockerClientForAdapter.ExecInContainerStdin(ctx, id, cmd, stdin)
}

// ctxRecordStore is a store that, like a database, writes nothing for a caller that has given up.
type ctxRecordStore struct{ *fakeBackupRecordStore }

func (s ctxRecordStore) Save(ctx context.Context, r *domain.BackupRecord) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return s.fakeBackupRecordStore.Save(ctx, r)
}

// A backup that is in the store is recorded as taken, also when the caller gave up during the wait for its WAL.
func TestDockerAdapterRecordsABackupWhoseCallerGaveUpWaiting(t *testing.T) {
	adapter, store, _, _, records := setupDockerAdapter(t)
	adapter.records = ctxRecordStore{records}
	adapter.walArchived = provisioner.NewPoller(time.Millisecond, time.Minute)
	adapter.SetDockerClient(&fakeDockerClientForAdapter{walPending: 1, walArchive: map[string][]byte{segment: []byte("w")}})
	inst, _ := store.FindByProjectID("dk-1")
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	ref, err := adapter.TriggerManual(ctx, inst)
	if err != nil || ref.Status != backupStatusCompleted {
		t.Fatalf("TriggerManual = %q, %v", ref.Status, err)
	}
	listed, err := records.ListByProject(context.Background(), "dk-1")
	if err != nil || len(listed) != 1 || listed[0].Status != backupStatusCompleted {
		t.Fatalf("records = %+v, %v", listed, err)
	}
}

// Our server may stop during the wait: the backup, which is in the store, is on record as taken before it.
func TestDockerAdapterRecordsABackupBeforeItWaitsForTheWAL(t *testing.T) {
	adapter, store, _, _, records := setupDockerAdapter(t)
	adapter.walArchived = provisioner.NewPoller(time.Millisecond, 20*time.Millisecond)
	var during []domain.BackupRecord
	adapter.SetDockerClient(&duringTheWait{fakeDockerClientForAdapter: &fakeDockerClientForAdapter{walArchive: map[string][]byte{}},
		look: func() { during, _ = records.ListByProject(context.Background(), "dk-1") }})
	inst, _ := store.FindByProjectID("dk-1")
	if _, err := adapter.TriggerManual(context.Background(), inst); err != nil {
		t.Fatalf("TriggerManual: %v", err)
	}
	if len(during) != 1 || during[0].Status != backupStatusCompleted {
		t.Fatalf("records while waiting = %+v", during)
	}
}

type duringTheWait struct {
	*fakeDockerClientForAdapter
	look func()
}

func (f *duringTheWait) ExecInContainerStdin(ctx context.Context, id string, cmd []string, stdin string) (string, error) {
	if strings.HasPrefix(stdin, switchWALSQL) {
		f.look()
	}
	return f.fakeDockerClientForAdapter.ExecInContainerStdin(ctx, id, cmd, stdin)
}
