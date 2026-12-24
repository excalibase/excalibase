package service

import (
	"errors"
	"fmt"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
)

// EXC-1288: a database that did not start says so in the project's reason, bare, without the platform's
// own names for the container.
func TestADatabaseThatDidNotStartIsTheProjectsReason(t *testing.T) {
	for _, why := range domain.DatabaseStartFailures {
		cause := fmt.Errorf("wait for postgres ready: %w", errors.Join(why, errors.New("container 4f9c2e of excalibase-proj-ab-postgres")))
		_, _, reason := provisionFailureOf(cause, &provisioner.ProvisionContext{})
		if reason != why.Error() {
			t.Errorf("reason %q, want %q", reason, why)
		}
	}
}
