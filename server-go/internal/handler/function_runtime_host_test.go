package handler

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/edgefn"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/freelimits"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/trust"
)

// fakeRuntimeHost stands in for any place a project's function runtime can live.
type fakeRuntimeHost struct {
	mu         sync.Mutex
	sandboxErr error
	exists     bool
	existsErr  error
	ensureErr  error
	state      k8s.DenoRolloutState
	capChanged bool
	calls      []string
	capBits    int64
	url        string
}

func (f *fakeRuntimeHost) record(call string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, call)
}

func (f *fakeRuntimeHost) RequireSandbox(context.Context) error {
	f.record("sandbox")
	return f.sandboxErr
}

func (f *fakeRuntimeHost) Exists(_ context.Context, ns string) (bool, error) {
	f.record("exists:" + ns)
	return f.exists, f.existsErr
}

func (f *fakeRuntimeHost) Ensure(_ context.Context, ns string, _ k8s.DenoRuntimeSpec) error {
	f.record("ensure:" + ns)
	return f.ensureErr
}

func (f *fakeRuntimeHost) Rollout(_ context.Context, ns string) (k8s.DenoRolloutState, error) {
	f.record("rollout:" + ns)
	return f.state, nil
}

func (f *fakeRuntimeHost) ApplyCap(_ context.Context, ns string, bits int64) (bool, error) {
	f.record("cap:" + ns)
	f.capBits = bits
	return f.capChanged, nil
}

func (f *fakeRuntimeHost) URL(ns string) string { return f.url + "/" + ns }

func (f *fakeRuntimeHost) called(call string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, c := range f.calls {
		if c == call {
			return true
		}
	}
	return false
}

func hostHandler(t *testing.T, host RuntimeHost) *FunctionHandler {
	t.Helper()
	store := &inMemoryInstanceStore{insts: map[string]*domain.DatabaseInstance{
		"proj_a": {ProjectID: "proj_a", Namespace: runtimeLimitsNS},
	}}
	h := NewFunctionHandler(edgefn.NewFunctionStore(t.TempDir()), nil, nil, store, nil, "")
	h.SetRuntimeHost(host, testDenoImage, "master")
	h.runtimeWait = runtimeWait{coldStart: time.Second, rollout: time.Second, poll: time.Millisecond, retry: time.Millisecond}
	return h
}

func TestARuntimeHostEnsuresTheRuntimeAndWaitsForItToRollOut(t *testing.T) {
	host := &fakeRuntimeHost{state: k8s.DenoRuntimeReady}
	h := hostHandler(t, host)
	if err := h.ensureRuntime(context.Background(), "proj_a", runtimeLimitsNS, time.Second); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"sandbox", "ensure:" + runtimeLimitsNS, "rollout:" + runtimeLimitsNS} {
		if !host.called(want) {
			t.Errorf("host never saw %q: %v", want, host.calls)
		}
	}
}

func TestARuntimeHostWithoutItsSandboxStopsTheRuntimeBeingCreated(t *testing.T) {
	host := &fakeRuntimeHost{sandboxErr: ErrSandboxUnavailable}
	h := hostHandler(t, host)
	if err := h.ensureRuntime(context.Background(), "proj_a", runtimeLimitsNS, time.Second); !errors.Is(err, ErrSandboxUnavailable) {
		t.Fatalf("got %v", err)
	}
	if host.called("ensure:" + runtimeLimitsNS) {
		t.Error("a runtime was created without its sandbox")
	}
}

// A limited owner gets no new runtime, and a host that cannot say whether one exists is not
// read as "it exists": the lookup failing closes the door too.
func TestARuntimeHostWhoseLookupFailsCreatesNothingForALimitedOwner(t *testing.T) {
	host := &fakeRuntimeHost{existsErr: errors.New("engine unreachable"), exists: true}
	h := hostHandler(t, host)
	h.SetContainerGate(trustGateOf(trust.Limited))
	if err := h.ensureRuntime(context.Background(), "proj_a", runtimeLimitsNS, time.Second); !errors.Is(err, trust.ErrVerificationRequired) {
		t.Fatalf("got %v, want the verification refusal", err)
	}
	if host.called("ensure:" + runtimeLimitsNS) {
		t.Error("a runtime was created although the host could not say whether one exists")
	}
}

func TestARuntimeHostWithoutARolloutTimesOut(t *testing.T) {
	host := &fakeRuntimeHost{state: k8s.DenoRuntimeRollingOut}
	h := hostHandler(t, host)
	if err := h.waitForRollout(context.Background(), runtimeLimitsNS, 20*time.Millisecond); !errors.Is(err, errRuntimeNotRolledOut) {
		t.Fatalf("got %v", err)
	}
	if !h.runtimeRestarting(context.Background(), "proj_a") {
		t.Error("a rolling runtime must read as restarting")
	}
}

func TestARuntimeHostCapsEveryRuntimeWhenLimitsAreEnforced(t *testing.T) {
	host := &fakeRuntimeHost{}
	h := hostHandler(t, host)
	h.SetFreeLimits(freelimits.New(features.NewStatic(features.FreeLimits), runtimeLimitsTable, fixedPlan{tier: domain.Free}).WithEgressCaps(fixedCaps{}, time.Now))
	h.EnforceRuntimeLimits(context.Background())
	if !host.called("cap:"+runtimeLimitsNS) || host.capBits != 1_000_000 {
		t.Fatalf("host cap %d, calls %v", host.capBits, host.calls)
	}
}

func TestARuntimeHostIsReachedAtItsOwnAddress(t *testing.T) {
	host := &fakeRuntimeHost{url: "http://runtime.test"}
	h := hostHandler(t, host)
	if _, err := h.ReplayRuntimeFor(context.Background(), "proj_a"); err != nil {
		t.Fatal(err)
	}
	if got := h.runtimeURL(runtimeLimitsNS); got != "http://runtime.test/"+runtimeLimitsNS {
		t.Errorf("client address %q", got)
	}
}

func TestARuntimeHostAbsentRuntimeIsNotRenderedEgress(t *testing.T) {
	host := &fakeRuntimeHost{exists: false}
	h := hostHandler(t, host)
	if err := h.renderEgress(context.Background(), "proj_a"); err != nil {
		t.Fatal(err)
	}
	if host.called("ensure:" + runtimeLimitsNS) {
		t.Error("an absent runtime was created by an egress change")
	}
}

func (f *fakeRuntimeHost) Servable(context.Context, string, k8s.DenoRuntimeSpec) (bool, error) {
	return false, nil
}
