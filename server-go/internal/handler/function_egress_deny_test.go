package handler

import (
	"context"
	"errors"
	"net/http"
	"net/netip"
	"strings"
	"testing"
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
