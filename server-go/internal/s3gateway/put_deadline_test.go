package s3gateway

import (
	"testing"

	"github.com/excalibase/provisioning-poc/internal/storagesvc"
)

// The service keeps counting a part's bytes for storagesvc.PartInFlightLimit
// after its link; a put the gateway let run longer than that would escape the count.
func TestAPartCannotRunLongerThanTheServiceKeepsCountingIt(t *testing.T) {
	if defaultPutDeadline > storagesvc.PartInFlightLimit {
		t.Fatalf("a put may run %s but a part is counted for only %s", defaultPutDeadline, storagesvc.PartInFlightLimit)
	}
}
