package schema

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

const ownCause = "lost contact with the platform database"

// A run that is stopped between two tries of a lock is told why it stopped, not that the table stayed busy.
func TestRun_AStopWhileWaitingForALockNamesItsReason(t *testing.T) {
	policy := LockPolicy{Timeout: time.Second, Retries: 2, Backoff: time.Hour}
	for _, tc := range []struct {
		name, want string
		context    func() (context.Context, context.CancelFunc)
	}{
		{"cancelled by the caller", "the request was cancelled", func() (context.Context, context.CancelFunc) {
			ctx, cancel := context.WithCancel(context.Background())
			time.AfterFunc(20*time.Millisecond, cancel)
			return ctx, cancel
		}},
		{"out of time", "its time limit was reached", func() (context.Context, context.CancelFunc) {
			return context.WithTimeout(context.Background(), 20*time.Millisecond)
		}},
		{"stopped for a reason of our own", "the service stopped it", func() (context.Context, context.CancelFunc) {
			ctx, cancel := context.WithCancelCause(context.Background())
			time.AfterFunc(20*time.Millisecond, func() { cancel(errors.New(ownCause)) })
			return ctx, func() { cancel(nil) }
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := tc.context()
			defer cancel()

			result := policy.run(ctx, true, "guide", lockTimedOut)

			if !strings.Contains(result.Error, tc.want) || !strings.Contains(result.Error, "was not applied") {
				t.Errorf("error %q, want it to name %q", result.Error, tc.want)
			}
			if strings.Contains(result.Error, "table is busy") || result.Guide != "guide" {
				t.Errorf("error %q, guide %q", result.Error, result.Guide)
			}
			if strings.Contains(result.Error, ownCause) {
				t.Errorf("error %q shows our own wording", result.Error)
			}
		})
	}
}
