package service

import (
	"context"
	"errors"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/provisioner"
)

// EXC-639 follow-up: a restored copy listed no migrations although its schema
// came with the data. The history is not in the backup, so the restore has to
// carry it like the platform-side settings.
func TestCarryingRestoredSettingsNeedsTheMigrationHistory(t *testing.T) {
	svc := NewProvisioningService(emptyInstanceStore(t), provisioner.NewFactory(), nil)
	svc.SetRestoredSettings(&recordingSettings{})
	if err := svc.CarryRestoredSettings(context.Background(), nil, "src", "dst"); !errors.Is(err, ErrMigrationHistoryNotConfigured) {
		t.Fatalf("CarryRestoredSettings = %v, want ErrMigrationHistoryNotConfigured", err)
	}
}

func TestCarryingRestoredSettingsCopiesTheMigrationHistory(t *testing.T) {
	svc := NewProvisioningService(emptyInstanceStore(t), provisioner.NewFactory(), nil)
	svc.SetRestoredSettings(&recordingSettings{})
	history := &recordingHistory{}
	svc.SetMigrationHistory(history)
	if err := svc.CarryRestoredSettings(context.Background(), nil, "src", "dst"); err != nil {
		t.Fatal(err)
	}
	if len(history.copies) != 1 || history.copies[0] != [2]string{"src", "dst"} {
		t.Fatalf("history copies = %v", history.copies)
	}
}

func TestCarryingRestoredSettingsFailsWhenTheHistoryCannotBeCopied(t *testing.T) {
	svc := NewProvisioningService(emptyInstanceStore(t), provisioner.NewFactory(), nil)
	svc.SetRestoredSettings(&recordingSettings{})
	svc.SetMigrationHistory(&recordingHistory{err: errors.New("disk full")})
	if err := svc.CarryRestoredSettings(context.Background(), nil, "src", "dst"); err == nil {
		t.Fatal("CarryRestoredSettings = nil, want the copy failure")
	}
}

type recordingHistory struct {
	copies [][2]string
	err    error
}

func (r *recordingHistory) CopyMigrationHistory(_ context.Context, sourceID, targetID string) error {
	r.copies = append(r.copies, [2]string{sourceID, targetID})
	return r.err
}
