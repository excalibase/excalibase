package service

import (
	"context"
	"errors"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

var errContainersDown = errors.New("platform database down")

type downContainers struct{}

func (downContainers) FindProject(context.Context, string) (*domain.Project, error) {
	return nil, errContainersDown
}

// What the list offers is what Restore accepts: never a backup whose project is gone (EXC-944).
func TestCanRestoreSaysWhatRestoreWouldAccept(t *testing.T) {
	backup := heldBackupRecord()
	f := newRestoreFixture(t, backup)
	if can, err := f.restorer.CanRestore(context.Background(), backup.OrgID, backup); err != nil || !can {
		t.Fatalf("a live project's backup: %v %v", can, err)
	}
	f.restorer.containers = restoreContainers{nil}
	if can, err := f.restorer.CanRestore(context.Background(), backup.OrgID, backup); err != nil || can {
		t.Fatalf("a deleted project's backup: %v %v", can, err)
	}
}

// A project that could not be read is an error, not a "no".
func TestCanRestoreReportsAProjectItCouldNotRead(t *testing.T) {
	backup := heldBackupRecord()
	f := newRestoreFixture(t, backup)
	f.restorer.containers = downContainers{}
	if _, err := f.restorer.CanRestore(context.Background(), backup.OrgID, backup); !errors.Is(err, errContainersDown) {
		t.Fatalf("err = %v", err)
	}
}
