package main

import (
	"context"
	"fmt"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/sites"
	"github.com/excalibase/provisioning-poc/internal/testutil/sitestest"
)

// A domain is added on day 0 and its DNS is right on day 3. It goes live, also when the pass had to wait from day 1 to day 8 and
// its seven days are over by then. One whose DNS is never right is dropped all the same.
func TestADomainPutRightWhileThePassWaitedIsNotDropped(t *testing.T) {
	for _, waits := range []bool{false, true} {
		for _, right := range []bool{false, true} {
			t.Run(fmt.Sprintf("waits %v, DNS right %v", waits, right), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) { domainBesideAWait(t, waits, right) })
			})
		}
	}
}

func domainBesideAWait(t *testing.T, waits, right bool) {
	store, publisher, zone, resolver := sitestest.NewMemoryStore(), &hostWatch{Publisher: sitestest.NewPublisher()}, sitestest.NewZone(), sitestest.NewResolver()
	hostnames := sitestest.NewMemoryHostnames()
	svc, err := sites.NewService(store, publisher, sitestest.NewOrigins(), sites.Options{BaseDomain: "excalibase.app", SpoolDir: t.TempDir(), Hostnames: hostnames,
		CustomDomains: &sites.CustomDomainOptions{Zone: zone, Target: "cname.excalibase.app", Resolver: resolver}})
	if err != nil {
		t.Fatal(err)
	}
	const siteID = "6f1c9a52-7f0e-4c1b-9f0a-0d5a3f6b7c11"
	if err := store.Create(t.Context(), &sites.Site{ID: siteID, ProjectID: "p1", Name: "shop", Hostname: "shop.excalibase.app", LiveDeployID: "d1"}, 5, 0); err != nil {
		t.Fatal(err)
	}
	d, err := svc.AddHostname(t.Context(), sites.AddHostnameRequest{ProjectID: "p1", SiteID: siteID, Hostname: "www.example.com", Actor: "me"})
	if err != nil {
		t.Fatal(err)
	}
	var closed atomic.Bool
	startHostnameSweep(t.Context(), svc, leaderOf(hostnameSweepLockID), func(context.Context) error {
		if closed.Load() {
			return service.ErrPlatformDatabaseOlder
		}
		return nil
	})
	day := 24 * time.Hour
	time.Sleep(day)
	closed.Store(waits)
	time.Sleep(2 * day)
	for _, r := range d.Records {
		if right && r.Purpose == sites.PurposeVerification {
			resolver.Add(r.Name, r.Value)
		}
	}
	time.Sleep(time.Hour)
	go certificatesFollow(t.Context(), zone)
	time.Sleep(5 * day)
	closed.Store(false)
	time.Sleep(time.Hour)
	synctest.Wait()
	got, err := hostnames.GetHostname(t.Context(), "p1", siteID, d.ID)
	if err != nil || (got != nil) != right || publisher.live.Load() != right {
		t.Errorf("the domain: %+v, live %v, %v", got, publisher.live.Load(), err)
	}
}

// certificatesFollow: the certificate is there within a minute, whenever the platform asks for it.
func certificatesFollow(ctx context.Context, zone *sitestest.Zone) {
	for ctx.Err() == nil {
		zone.SetState("www.example.com", "active", "active")
		select {
		case <-ctx.Done():
		case <-time.After(time.Minute):
		}
	}
}
