package handler

import (
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/service"
)

// EXC-1219: a project stopped because its database does not take writes yet
// has to say that to its owner, not to staff alone.
func TestACustomerReadsThatWritesAreStillStopped(t *testing.T) {
	if got := publicFailureMessage(service.RestoreWritesStillStopped); got != service.RestoreWritesStillStopped {
		t.Errorf("message = %q", got)
	}
}

// Sentences stored before EXC-1219 stay readable to their owner.
func TestACustomerStillReadsAnEarlierPutBack(t *testing.T) {
	const stored = "the restore did not complete. The database is back to the copy taken at 2026-12-01T10:00:00Z " +
		"(backup proj-a-backup-1); anything written after that time may be missing"
	if got := publicFailureMessage(stored); got != stored {
		t.Errorf("message = %q", got)
	}
}

func (s *inMemoryInstanceStore) UpdateRestoreRun(*domain.DatabaseInstance, string, string) error {
	return nil
}
