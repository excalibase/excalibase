package service

import (
	"context"
	"errors"
	"testing"
	"time"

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

// A database that closes no segment, one still recovering, does not stand in the way of the way back.
func TestDockerAdapterShipsTheLastWALOfADatabaseThatClosesNone(t *testing.T) {
	adapter, store, _, uploader, _ := setupDockerAdapter(t)
	dc := &fakeDockerClientForAdapter{walName: "recovery is in progress", walArchive: map[string][]byte{segment: []byte("w")}}
	adapter.SetDockerClient(dc)
	inst, _ := store.FindByProjectID("dk-1")
	if err := adapter.shipLastWAL(context.Background(), dc, inst); err != nil {
		t.Fatalf("shipLastWAL = %v", err)
	}
	if len(uploader.objects) != 1 {
		t.Fatalf("shipped %d objects", len(uploader.objects))
	}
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
