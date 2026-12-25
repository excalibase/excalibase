package handler

import (
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// EXC-1288: the customer reads these as they are, and they are classed.
func TestACustomerReadsWhyTheDatabaseDidNotStart(t *testing.T) {
	for _, why := range domain.DatabaseStartFailures {
		if got := publicFailureMessage(why.Error()); got != why.Error() {
			t.Errorf("customer reads %q for %q", got, why)
		}
		if kind := domain.ClassifyFailure(why.Error()); kind != domain.FailureTimeout && kind != domain.FailureCrashing {
			t.Errorf("%q is classed %q", why, kind)
		}
	}
}
