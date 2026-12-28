package handler

import (
	"fmt"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/service"
)

// EXC-1395: the sentences about a database that may be in use reach the customer, those older rows hold too.
func TestACustomerReadsTheSentencesOfAnOpenedRestore(t *testing.T) {
	for _, sentence := range []string{
		service.RestoreOpeningUnknownReason,
		fmt.Sprintf(service.RestoreOpeningUnknownFormat, "safety-1"),
		service.RestoreOpenedUncheckedReason,
		service.RestoreOpenedUncheckedReasonBefore,
		fmt.Sprintf(service.RestoreOpenedUncheckedFormat, "safety-1"),
		fmt.Sprintf(service.RestoreOpenedUncheckedFormatBefore, "safety-1"),
		fmt.Sprintf(service.RestorePutBackUncheckedFormat, "safety-1"),
		fmt.Sprintf(service.RestorePutBackUncheckedBefore, "safety-1"),
	} {
		if publicFailureMessage(sentence) == "" {
			t.Errorf("withheld from the customer: %q", sentence)
		}
		if publicFailureMessage(sentence+": dial tcp 10.0.0.1") != "" {
			t.Errorf("shown with something appended: %q", sentence)
		}
	}
}
