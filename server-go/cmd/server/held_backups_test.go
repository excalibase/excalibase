package main

import (
	"context"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// heldStore is a platform store that records held backups and finds the container of a database.
type heldStore struct{ *poolStore }

func (heldStore) SettleHeldServiceBackups(context.Context, string, string) (bool, error) { return false, nil }
func (heldStore) BeginHeldServiceBackup(context.Context, storage.HeldServiceBackupStart) error {
	return nil
}
func (heldStore) FinishHeldServiceBackup(context.Context, string, int64) error { return nil }
func (heldStore) FailHeldServiceBackup(context.Context, string, string) error  { return nil }
func (heldStore) ProjectForDatabase(context.Context, string) (*domain.Project, error) {
	return nil, storage.ErrContainerNotFound
}

func TestTheHeldBackupWriterNeedsAStoreThatRecordsThem(t *testing.T) {
	backups := service.StaticBackupStorage(&domain.S3Credentials{Bucket: "bk"})
	flags := features.NewStatic(features.HeldBackupWriter)
	if heldBackupWriterOf(heldStore{newPoolStore(t)}, backups, flags) == nil {
		t.Fatal("a store that records held backups gets a writer")
	}
	if heldBackupWriterOf(newPoolStore(t), backups, flags) != nil {
		t.Fatal("a store that cannot record them gets none")
	}
}
