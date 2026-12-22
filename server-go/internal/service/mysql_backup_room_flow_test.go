package service

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

func restoreBackupRefusals() []error {
	return []error{ErrNoRoomForRestoreBackup, ErrBackupRoomUnknown}
}

func TestInPlaceRestoreSaysWhyItsSafetyBackupWasRefused(t *testing.T) {
	for _, refusal := range restoreBackupRefusals() {
		world, restore := newInPlaceWorld(t, inPlaceProject())
		world.backupErr = fmt.Errorf("wrapped: %w", refusal)
		err := restore.Restore(context.Background(), world, inPlaceProject().ProjectID, domain.RestoreRequest{})
		if got := publicRestoreFailure(err); got != refusal.Error() {
			t.Errorf("reason %q, want %q", got, refusal.Error())
		}
	}
}

func TestCopyOfNowSaysWhyItsBackupWasRefused(t *testing.T) {
	for _, refusal := range restoreBackupRefusals() {
		lab := newMySQLAdapterLab(t, sourceKeys()...)
		lab.cronJobWithWorkDisk(t, "5Gi")
		if errors.Is(refusal, ErrBackupRoomUnknown) {
			lab.mock.VolumeRoomErr = errors.New("api down")
		} else {
			lab.room(testGi, false)
		}
		svc := NewBackupService(nil, k8s.NewMockClient(), t.TempDir(), StaticBackupStorage(platformStore()))
		svc.RegisterEngineAdapter(domain.ModeK8s, domain.MySQL, lab.adapter)
		_, err := svc.pinCopyToNow(context.Background(), lab.source, lab.adapter, domain.RestoreRequest{CopyNow: true})
		if got := publicRestoreFailure(err); got != refusal.Error() {
			t.Errorf("reason %q, want %q (%v)", got, refusal.Error(), err)
		}
	}
}

func TestRequestedBackupNeedsRoom(t *testing.T) {
	lab := newMySQLAdapterLab(t, sourceKeys()...)
	lab.cronJobWithWorkDisk(t, "5Gi")
	store, err := storage.NewFileSystemStore(t.TempDir())
	if err != nil || store.Create(lab.source) != nil {
		t.Fatal("store the project", err)
	}
	svc := NewBackupService(store, k8s.NewMockClient(), t.TempDir(), StaticBackupStorage(platformStore()))
	svc.RegisterEngineAdapter(domain.ModeK8s, domain.MySQL, lab.adapter)

	lab.room(testGi, false)
	if _, err := svc.TriggerRequestedBackup(context.Background(), lab.source.ProjectID); !errors.Is(err, ErrNoRoomForBackup) {
		t.Fatalf("err = %v, want ErrNoRoomForBackup", err)
	}
	if len(lab.manualJobs()) != 0 {
		t.Fatal("a refused backup was started")
	}
	if err := svc.RequireRestoreBackupRoom(context.Background(), lab.source); !errors.Is(err, ErrNoRoomForRestoreBackup) {
		t.Fatalf("err = %v, want ErrNoRoomForRestoreBackup", err)
	}

	lab.room(10*testGi, false)
	if err := svc.RequireRestoreBackupRoom(context.Background(), lab.source); err != nil {
		t.Fatalf("with room: %v", err)
	}
	if _, err := svc.TriggerRequestedBackup(context.Background(), lab.source.ProjectID); err != nil || len(lab.manualJobs()) != 1 {
		t.Fatalf("with room: %v", err)
	}
}
