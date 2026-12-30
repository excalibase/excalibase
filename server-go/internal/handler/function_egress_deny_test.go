package handler

import (
	"context"
	"errors"
	"net/http"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/k8s"
)

var installDeny = []string{"198.51.100.0/24"}

func denyFixture(t *testing.T, answers map[string][]netip.Addr) egressFixture {
	t.Helper()
	f := setupEgressHandler(t)
	f.handler.SetRuntimeExtraDeny(installDeny)
	f.handler.SetEgressLookup(func(_ context.Context, host string) ([]netip.Addr, error) {
		if addrs, ok := answers[host]; ok {
			return addrs, nil
		}
		return nil, errors.New("no such host")
	})
	return f
}

func putHosts(f egressFixture, hosts ...string) int {
	return doJSON(f.router, "PUT", testEgressPath, map[string][]string{"allowedHosts": hosts}).Code
}

func TestEgressDeny_RefusesAnIPInsideTheInstallRanges(t *testing.T) {
	f := denyFixture(t, nil)
	w := doJSON(f.router, "PUT", testEgressPath, map[string][]string{"allowedHosts": {"198.51.100.7:6443"}})
	if w.Code != http.StatusBadRequest {
		t.Fatalf("got %d (%s)", w.Code, w.Body.String())
	}
	if strings.Contains(w.Body.String(), "198.51.100") {
		t.Fatalf("the message must not repeat the install's address: %s", w.Body.String())
	}
	if got, _ := f.egress.GetEgressHosts(testEgressProject); len(got) != 0 {
		t.Fatalf("a refused list must not be stored: %v", got)
	}
}

func TestEgressDeny_RefusesANameThatResolvesIntoTheInstallRanges(t *testing.T) {
	f := denyFixture(t, map[string][]netip.Addr{"db.customer.example": {netip.MustParseAddr("198.51.100.20")}})
	if code := putHosts(f, "db.customer.example:10250"); code != http.StatusBadRequest {
		t.Fatalf("got %d", code)
	}
}

// The control: the same path, a name outside the ranges, passes.
func TestEgressDeny_AllowsANameOutsideTheInstallRanges(t *testing.T) {
	f := denyFixture(t, map[string][]netip.Addr{"api.customer.example": {netip.MustParseAddr("192.0.2.9")}})
	if code := putHosts(f, "api.customer.example"); code != http.StatusOK {
		t.Fatalf("got %d", code)
	}
}

func TestEgressDeny_AUnresolvableNameIsNotRefused(t *testing.T) {
	f := denyFixture(t, nil)
	if code := putHosts(f, "later.customer.example"); code != http.StatusOK {
		t.Fatalf("a name that does not resolve yet is the network fence's to hold, got %d", code)
	}
}

func TestEgressDeny_WithoutTheListNothingIsLookedUp(t *testing.T) {
	f := setupEgressHandler(t)
	f.handler.SetEgressLookup(func(context.Context, string) ([]netip.Addr, error) {
		t.Fatal("no list, no lookup")
		return nil, nil
	})
	if code := putHosts(f, "api.customer.example"); code != http.StatusOK {
		t.Fatalf("got %d", code)
	}
}

func TestEgressDeny_SpecCarriesTheList(t *testing.T) {
	f := denyFixture(t, nil)
	if got := f.handler.denoRuntimeSpecFor(testEgressProject).ExtraDenyCIDRs; len(got) != 1 || got[0] != installDeny[0] {
		t.Fatalf("spec list = %v", got)
	}
}

// A runtime made before the list was configured takes it when provisioning starts.
func TestEgressDeny_StartupReconcileHandsTheListToAnExistingRuntime(t *testing.T) {
	rt := newRestartableRuntime(t, "boot-1")
	h, store, fake := newReplayHandler(t, rt)
	saveReplayFn(t, store, "alpha", "")
	fake.hasRuntime = true
	h.SetRuntimeExtraDeny(installDeny)
	h.ReconcileRuntimes(context.Background())
	if got := fake.lastSpec.ExtraDenyCIDRs; len(got) != 1 || got[0] != installDeny[0] {
		t.Fatalf("the live runtime's ensure got %v", got)
	}
}

// A runtime made before the API's name was fenced by name gets it when provisioning starts.
func TestOwnAPI_StartupReconcileHandsTheHostToAnExistingRuntime(t *testing.T) {
	rt := newRestartableRuntime(t, "boot-1")
	h, store, fake := newReplayHandler(t, rt)
	saveReplayFn(t, store, "alpha", "")
	fake.hasRuntime = true
	h.SetRuntimeEdge(k8s.EdgePeer{Namespace: "edge", Labels: map[string]string{"app": "edge"}, Ports: []int{8443}})
	h.SetRuntimeCiliumFQDN(true)
	h.ReconcileRuntimes(context.Background())
	if got := fake.lastSpec; !got.CiliumFQDN || len(got.PlatformHosts) != 1 || got.PlatformHosts[0] != "api.test.io:443" {
		t.Fatalf("the live runtime's ensure got %v (by name %v)", got.PlatformHosts, got.CiliumFQDN)
	}
}

// overwrittenFence is a cluster where a copy of the previous release writes its fence after the first new one.
type overwrittenFence struct {
	replayK8s
	stop func()
}

func (f *overwrittenFence) EnsureDenoRuntime(ctx context.Context, ns string, spec k8s.DenoRuntimeSpec) error {
	if err := f.replayK8s.EnsureDenoRuntime(ctx, ns, spec); err != nil || f.ensured > 1 {
		return err
	}
	f.lastSpec.CiliumFQDN = false
	if f.stop != nil {
		f.stop()
	}
	return nil
}

// During an update a copy of the previous release can write last: the second look puts the new fence back.
func TestOwnAPI_AFenceAnOlderCopyWroteLastIsPutBack(t *testing.T) {
	for name, tc := range map[string]struct {
		stops  bool
		looks  int
		byName bool
	}{
		"the platform goes on": {false, 2, true},
		"it stops in between":  {true, 1, false},
	} {
		t.Run(name, func(t *testing.T) {
			h, store, _ := newReplayHandler(t, newRestartableRuntime(t, "boot-1"))
			saveReplayFn(t, store, "alpha", "")
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			fence := &overwrittenFence{replayK8s: replayK8s{hasRuntime: true}}
			again := time.Millisecond
			if tc.stops {
				fence.stop, again = cancel, time.Hour
			}
			h.SetK8sClient(fence, testDenoImage, "master-secret")
			h.SetRuntimeCiliumFQDN(true)
			h.ReconcileRuntimesAtStart(ctx, again)
			if fence.ensured != tc.looks || fence.lastSpec.CiliumFQDN != tc.byName {
				t.Fatalf("looks = %d, by name = %v", fence.ensured, fence.lastSpec.CiliumFQDN)
			}
		})
	}
}
