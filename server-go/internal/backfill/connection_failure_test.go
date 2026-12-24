package backfill

import (
	"context"
	"net"
	"syscall"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/dbconn"
)

func TestRunThatLosesTheDatabaseKeepsNoDriverError(t *testing.T) {
	down := &net.OpError{Op: "dial", Net: "tcp", Err: syscall.ECONNREFUSED}
	if got := failureMessage(down); got != dbconn.NotRun {
		t.Fatalf("message = %q", got)
	}
	if got := failureMessage(context.Canceled); got != context.Canceled.Error() {
		t.Fatalf("other errors changed: %q", got)
	}
}
