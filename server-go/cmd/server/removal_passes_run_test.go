package main

import (
	"context"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/sites"
	"github.com/excalibase/provisioning-poc/internal/testutil/locktest"
	"github.com/excalibase/provisioning-poc/internal/testutil/sitestest"
)

// runsOnlyOnceAllowed starts a pass the way the server does: it does nothing in three of its turns while removing is refused, and
// does its work in the first turn after that. start answers how to see that it worked.
func runsOnlyOnceAllowed(t *testing.T, every time.Duration, start func(t *testing.T, refuse func(context.Context) error) (worked func() bool)) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) {
		var allowed atomic.Bool
		worked := start(t, func(context.Context) error {
			if allowed.Load() {
				return nil
			}
			return service.ErrPlatformDatabaseOlder
		})
		time.Sleep(3*every + every/2)
		synctest.Wait()
		if worked() {
			t.Error("it did its work while removing was refused")
		}
		allowed.Store(true)
		time.Sleep(every)
		synctest.Wait()
		if !worked() {
			t.Error("removing is allowed again, and it did not do its work")
		}
	})
}

func leaderOf(key int64) *service.Leadership {
	return service.NewLeadership(locktest.NewSource().Lock(key))
}

func TestThePassOverSitePreviewsWaitsForTheGate(t *testing.T) {
	runsOnlyOnceAllowed(t, previewSweepInterval, func(t *testing.T, refuse func(context.Context) error) func() bool {
		store := sitestest.NewMemoryStore()
		previews := sitestest.NewMemoryPreviews(store)
		previews.Previews["v1"] = sites.Preview{ID: "v1", ProjectID: "p1", SiteID: "s1", Hostname: "shop-pr-1.excalibase.app", Status: sites.PreviewRemoving}
		sitesSvc, err := sites.NewService(store, sitestest.NewPublisher(), sitestest.NewOrigins(),
			sites.Options{BaseDomain: "excalibase.app", SpoolDir: t.TempDir(), Previews: previews})
		if err != nil {
			t.Fatal(err)
		}
		startPreviewSweep(t.Context(), sitesSvc, leaderOf(previewSweepLockID), refuse)
		return func() bool {
			left, err := previews.GetPreview(t.Context(), "p1", "s1", "v1")
			return err == nil && left == nil
		}
	})
}

func TestThePassOverAppPreviewsWaitsForTheGate(t *testing.T) {
	runsOnlyOnceAllowed(t, appPreviewSweepInterval, func(t *testing.T, refuse func(context.Context) error) func() bool {
		sweep := &countingSweep{}
		runAppPreviewSweep(t.Context(), sweep, leaderOf(appPreviewSweepLockID), appPreviewSweepInterval, refuse)
		return func() bool { return sweep.passes.Load() > 0 }
	})
}
