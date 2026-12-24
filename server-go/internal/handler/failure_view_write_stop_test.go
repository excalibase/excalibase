package handler

import (
	"testing"

	"github.com/excalibase/provisioning-poc/internal/service"
)

// EXC-1219: a project stopped because its database does not take writes yet
// has to say that to its owner, not to staff alone.
func TestACustomerReadsThatWritesAreStillStopped(t *testing.T) {
	if got := publicFailureMessage(service.RestoreWritesStillStopped); got != service.RestoreWritesStillStopped {
		t.Errorf("message = %q", got)
	}
}
