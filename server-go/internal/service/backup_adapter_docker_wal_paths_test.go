package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
)

// EXC-1284: what a database that cannot store its WAL does to the other operations of a single host.

func TestDockerConvertPutsTheOldServerBackWhenItsLastWALIsNotArchived(t *testing.T) {
	w := newDockerUpgradeWorld(t)
	w.engine.walPending = 1
	w.upgrader.adapter.walArchived = provisioner.NewPoller(time.Millisecond, 20*time.Millisecond)
	outcome := w.upgrader.Convert(context.Background(), w.inst, w.run(), w.progress)
	if !outcome.RolledBack || outcome.Converted || !errors.Is(outcome.Cause, ErrWALNotArchived) {
		t.Fatalf("outcome = %+v", outcome)
	}
	w.assertPutBack(t)
	if w.called("dump") || w.progress.converted != nil {
		t.Fatalf("the upgrade went on: %v", w.engine.calls)
	}
}

// A pause and a deletion go on: the backup holds the data up to its end. The customer is told nothing; staff hear
// of the database from the sweep while it runs.
func TestPauseAndDeletionGoOnWithABackupWhenArchivingIsStuck(t *testing.T) {
	for name, reason := range map[string]string{"pause": domain.PauseReasonManual, "deletion": PauseReasonDeletion} {
		t.Run(name, func(t *testing.T) {
			adapter, store, _, _, records := setupDockerAdapter(t)
			adapter.walArchived = provisioner.NewPoller(time.Millisecond, 20*time.Millisecond)
			adapter.SetDockerClient(&fakeDockerClientForAdapter{walPending: 1, walArchive: map[string][]byte{}})
			inst, _ := store.FindByProjectID("dk-1")
			on := true
			inst.BackupEnabled, inst.Status, inst.DeploymentMode = &on, string(domain.StatusActive), domain.ModeDocker
			if err := store.Update(inst); err != nil {
				t.Fatal(err)
			}
			pauser := &fakePauser{}
			pause := NewPauseService(PauseServiceConfig{Instances: store,
				Backups: NewBackupServiceWithAdapters(store, map[domain.DeploymentMode]BackupAdapter{domain.ModeDocker: adapter}, ""),
				Pausers: map[domain.DeploymentMode]provisioner.Pauser{domain.ModeDocker: pauser}})
			if err := pause.Pause(context.Background(), "dk-1", reason); err != nil {
				t.Fatalf("Pause: %v", err)
			}
			row, _ := store.FindByProjectID("dk-1")
			listed, _ := records.ListByProject(context.Background(), "dk-1")
			if pauser.pauseCalls != 1 || row.FailureReason != "" || len(listed) != 1 || listed[0].Status != backupStatusCompleted {
				t.Fatalf("stopped %d times, reason %q, records %+v", pauser.pauseCalls, row.FailureReason, listed)
			}
		})
	}
}

// A store that refuses our keys takes nothing: the WAL stays in the container and the database is not removed.
func TestDockerAdapterKeepsTheWALAStoreRefuses(t *testing.T) {
	adapter, store, _, uploader, _ := setupDockerAdapter(t)
	dc := &fakeDockerClientForAdapter{walArchive: map[string][]byte{segment: []byte("w")}}
	adapter.SetDockerClient(dc)
	inst, _ := store.FindByProjectID("dk-1")
	uploader.failOn = "backups/"
	if err := adapter.shipLastWAL(context.Background(), dc, inst); err == nil {
		t.Fatal("refused uploads reported as shipped")
	}
	if len(dc.walArchive) != 1 {
		t.Fatalf("left in the container: %v", dc.walArchive)
	}
	uploader.failOn = ""
	if err := adapter.shipLastWAL(context.Background(), dc, inst); err != nil || len(dc.walArchive) != 0 {
		t.Fatalf("once the keys work: %v, left %v", err, dc.walArchive)
	}
}
