package handler

import (
	"fmt"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/service"
)

// EXC-1395: what a restore says of a database it could not open reaches the customer as written.
func TestADatabaseThatCouldNotBeOpenedIsSaidAsWritten(t *testing.T) {
	for _, sentence := range []string{
		service.RestoreNotOpenedReason,
		fmt.Sprintf(service.RestoreNotOpenedFormat, "b-1"),
		fmt.Sprintf(service.RestorePutBackNotOpenedFormat, "b-1"),
		fmt.Sprintf(service.RestorePutBackNotOpenedFormat, "b-1") + fmt.Sprintf(service.RestoreCheckedCopyFormat, "b-2"),
	} {
		if got := publicFailureMessage(sentence); got != sentence {
			t.Errorf("%q is answered as %q", sentence, got)
		}
	}
}
