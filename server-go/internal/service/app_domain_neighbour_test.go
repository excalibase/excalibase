package service

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/apphost"
)

// unreadableApp is a runtime that cannot say where one app runs.
type unreadableApp struct {
	*fakeCluster
	id string
}

func (c unreadableApp) AppWorkloadName(ctx context.Context, namespace, appID, appName string) (string, error) {
	if appID == c.id {
		return "", errors.New("its record cannot be read")
	}
	return c.fakeCluster.AppWorkloadName(ctx, namespace, appID, appName)
}

// Another app that cannot be read keeps no domain that moved away, and costs none that did not.
func TestSweep_AnotherAppThatCannotBeReadChangesNothing(t *testing.T) {
	for name, moved := range map[string]bool{"moved away": true, "still here": false} {
		t.Run(name, func(t *testing.T) {
			f := newRenamedDomain(t)
			f.addApp("other", "other")
			f.deployApp(t, "other")
			f.renameApp("other", "other-two")
			f.svc.runtime = unreadableApp{f.cluster, "other"}
			if !moved {
				f.days(5)
				f.wantKept(t)
				return
			}
			f.dns.point(ownDomain, "elsewhere.example.net")
			f.days(3)
			f.wantTakenOff(t)
		})
	}
}

// duringLookup runs then in the middle of a check, after the app was read and before its address is compared.
type duringLookup struct {
	CNAMEResolver
	then func()
}

func (d duringLookup) CNAME(ctx context.Context, host string) (string, error) {
	d.then()
	return d.CNAMEResolver.CNAME(ctx, host)
}

func TestRename_DuringACheckCountsNothing(t *testing.T) {
	for _, target := range []string{oldHost, newHost} {
		f := newRenamedDomain(t)
		f.dom.dns = duringLookup{f.dns, func() { f.rename(appNewName) }}
		f.dns.point(ownDomain, target)
		f.days(1)
		f.wantServed(t, "storefront")
	}
}

// Renames, checks and a second click on Verify at the same moment.
func TestRename_WhileCheckedAndVerifiedKeepsTheDomain(t *testing.T) {
	f := newRenamedDomain(t)
	checkedLater := f.now.Add(25 * time.Hour)
	f.dom.now = func() time.Time { return checkedLater } // the first check of them is due
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() { f.rename([]string{appNewName, "storefront"}[i%2]) })
		wg.Go(func() { f.dom.Sweep(context.Background()) })
		wg.Go(func() { _, _ = f.dom.Verify(context.Background(), f.app.ProjectID, f.app.ID, f.d.ID) })
	}
	wg.Wait()
	if got := f.store.status(f.d.ID); !apphost.DomainRoutable(got.Status) || got.ConsecutiveFailures != 0 {
		t.Errorf("the domain is %s after %d failures", got.Status, got.ConsecutiveFailures)
	}
}
