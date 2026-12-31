package adminconsole

import (
	"context"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/excalibase/provisioning-poc/internal/storage"
)

type claimNames struct {
	storage.DueWorkStore
	names *[]string
}

func (c claimNames) ClaimDueWork(ctx context.Context, owner string, now time.Time, lease time.Duration, limit int, kinds []string) ([]storage.DueWork, error) {
	*c.names = append(*c.names, owner)
	return c.DueWorkStore.ClaimDueWork(ctx, owner, now, lease, limit, kinds)
}

// The queue gives a failed claim back by its name alone, so closing and opening never claim under the same one.
func TestClosingAndOpeningNeverClaimUnderOneName(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld()
		svc, _ := w.boot()
		names := []string{}
		svc.UseQueue(claimNames{w.queue.as(func() error { return nil }), &names}, "one")
		for range 3 {
			svc.FinishUnsettled(context.Background())
			synctest.Wait()
		}
		slices.Sort(names)
		if all := len(names); all != 6 || len(slices.Compact(names)) != all {
			t.Errorf("%d claims under the names %v", all, names)
		}
	})
}
