package storage

import (
	"errors"
	"fmt"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// ErrDeletionProtected refuses deleting a project whose owner turned deletion protection on. Nothing is torn down.
var ErrDeletionProtected = errors.New("deletion protection is enabled")

// CheckNotProtected refuses a deletion claim of a protected project. A deletion already begun goes on: what was
// removed does not come back. Every store asks it of the row as it stands when it writes.
func CheckNotProtected(projectID, status string, protected bool) error {
	if !protected || domain.IsDeletionStatus(status) {
		return nil
	}
	return fmt.Errorf("%w for %s", ErrDeletionProtected, projectID)
}

// DeletionRequestRecorder writes what a DELETE asked for, and only that, while the project is in the status it was
// read in and not protected.
type DeletionRequestRecorder interface {
	RecordDeletionRequest(inst *domain.DatabaseInstance) error
}

// DeletionProtectionWriter switches the protection and writes nothing else, only while the project is in the status
// it was read in.
type DeletionProtectionWriter interface {
	WriteDeletionProtection(projectID string, enabled bool, expected string) error
}
