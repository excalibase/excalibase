package main

import (
	"context"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// parityStore is a platform store that can also read container parity.
type parityStore struct{ *poolStore }

func (parityStore) ContainerParity(context.Context) (domain.ContainerParity, error) {
	return domain.ContainerParity{}, nil
}

func TestContainerParityCheckIsScheduledOnlyWhereTheStoreCanRead(t *testing.T) {
	alerts := service.NewAlertingService(t.TempDir())

	if stop := startContainerParity(newPoolStore(t), alerts, nil, nil, nil); stop != nil {
		stop()
		t.Fatal("a store that cannot read parity has nothing to check")
	}
	stop := startContainerParity(parityStore{newPoolStore(t)}, alerts, nil, nil, nil)
	if stop == nil {
		t.Fatal("the parity check is not scheduled for a store that can read it")
	}
	stop()
}

// retainedParityStore is a platform store that also holds retained service backups.
type retainedParityStore struct{ parityStore }

func (retainedParityStore) DueRetainedServiceBackups(context.Context, int) ([]storage.RetainedServiceBackup, error) {
	return nil, nil
}

func (retainedParityStore) RecordRetainedServiceBackupFailure(context.Context, string, string, time.Duration) error {
	return nil
}

func (retainedParityStore) StuckRetainedServiceBackups(context.Context, int) (int, error) {
	return 0, nil
}

func (retainedParityStore) DeleteRetainedServiceBackup(context.Context, string) error { return nil }

func TestTheRetainedBackupPurgeNeedsAStoreThatHoldsThemAndABackupStore(t *testing.T) {
	configured := service.StaticBackupStorage(&domain.S3Credentials{Bucket: "bk"})
	withRetained := retainedParityStore{parityStore{newPoolStore(t)}}
	if serviceBackupPurgerOf(withRetained, configured, nil) == nil {
		t.Fatal("a store that holds retained backups, with a backup store, is purged")
	}
	if serviceBackupPurgerOf(withRetained, nil, nil) != nil {
		t.Fatal("with no backup store there is nothing to remove objects from")
	}
	if serviceBackupPurgerOf(newPoolStore(t), configured, nil) != nil {
		t.Fatal("a store without retained backups has nothing to purge")
	}
}
