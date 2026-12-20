package handler

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/edgefn"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/freelimits"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

const runtimeLimitsNS = "ns-a"

type fixedPlan struct{ tier domain.TierType }

func (p fixedPlan) ProjectPlanTier(context.Context, string) (domain.TierType, error) {
	return p.tier, nil
}

type fixedCaps struct {
	over bool
	err  error
}

func (c fixedCaps) ProjectOverEgressCap(context.Context, string, time.Time) (bool, error) {
	return c.over, c.err
}

var runtimeLimitsTable = config.FreeLimitsConfig{
	Free:     config.PlanLimits{EgressBitsPerSecond: 1_000_000},
	FreeCap:  config.EgressCap{MonthlyBytes: 1000, ThrottleBitsPerSecond: 64_000},
	Standard: config.PlanLimits{},
}

// runtimeLimitsHandler is a handler whose one project already runs a function runtime at liveCap.
func runtimeLimitsHandler(t *testing.T, flags features.Flags, tier domain.TierType, caps freelimits.EgressCaps, liveCap int64) (*FunctionHandler, *k8s.MockClient) {
	t.Helper()
	store := &inMemoryInstanceStore{insts: map[string]*domain.DatabaseInstance{
		"proj_a": {ProjectID: "proj_a", Namespace: runtimeLimitsNS},
	}}
	mock := k8s.NewMockClient()
	mock.DenoRuntimes[runtimeLimitsNS] = true
	mock.DenoSpecs[runtimeLimitsNS] = k8s.DenoRuntimeSpec{EgressBitsPerSecond: liveCap}
	h := NewFunctionHandler(edgefn.NewFunctionStore(t.TempDir()), nil, nil, store, nil, "")
	h.SetK8sClient(mock, testDenoImage, "master")
	resolver := freelimits.New(flags, runtimeLimitsTable, fixedPlan{tier: tier}).WithEgressCaps(caps, time.Now)
	h.SetFreeLimits(resolver)
	return h, mock
}

func liveCapOf(mock *k8s.MockClient) int64 {
	return mock.DenoSpecs[runtimeLimitsNS].EgressBitsPerSecond
}

func TestARunningFreeRuntimeIsCappedWhenLimitsAreEnforced(t *testing.T) {
	h, mock := runtimeLimitsHandler(t, features.NewStatic(features.FreeLimits), domain.Free, fixedCaps{}, 0)
	h.EnforceRuntimeLimits(context.Background())
	if got := liveCapOf(mock); got != 1_000_000 {
		t.Errorf("cap %d", got)
	}
}

func TestARuntimeLeavingFreeLosesItsCap(t *testing.T) {
	h, mock := runtimeLimitsHandler(t, features.NewStatic(features.FreeLimits), domain.Standard, fixedCaps{}, 1_000_000)
	h.EnforceRuntimeLimits(context.Background())
	if got := liveCapOf(mock); got != 0 {
		t.Errorf("cap %d", got)
	}
}

func TestARuntimeOverItsMonthlyAllowanceIsThrottled(t *testing.T) {
	h, mock := runtimeLimitsHandler(t, features.NewStatic(features.FreeLimits), domain.Free, fixedCaps{over: true}, 1_000_000)
	h.EnforceRuntimeLimits(context.Background())
	if got := liveCapOf(mock); got != 64_000 {
		t.Errorf("cap %d", got)
	}
}

func TestARuntimeIsLeftAloneWhenItsMonthlyStateCannotBeRead(t *testing.T) {
	h, mock := runtimeLimitsHandler(t, features.NewStatic(features.FreeLimits), domain.Free, fixedCaps{err: errors.New("db down")}, 0)
	h.EnforceRuntimeLimits(context.Background())
	if got := liveCapOf(mock); got != 0 {
		t.Errorf("cap %d: a guess must not roll the runtime", got)
	}
}

func TestNoRuntimeIsChangedWhileTheFlagIsOff(t *testing.T) {
	h, mock := runtimeLimitsHandler(t, features.NewStatic(), domain.Free, fixedCaps{}, 500)
	h.EnforceRuntimeLimits(context.Background())
	if got := liveCapOf(mock); got != 500 {
		t.Errorf("cap %d", got)
	}
}

func TestASingleHostWithNoKubernetesChangesNothing(t *testing.T) {
	h, _ := runtimeLimitsHandler(t, features.NewStatic(features.FreeLimits), domain.Free, fixedCaps{}, 0)
	h.SetK8sClient(nil, "", "")
	h.EnforceRuntimeLimits(context.Background())
}

func TestAFailingProjectListChangesNoRuntime(t *testing.T) {
	h, mock := runtimeLimitsHandler(t, features.NewStatic(features.FreeLimits), domain.Free, fixedCaps{}, 0)
	h.instanceStore = &inMemoryInstanceStore{findAllErr: errors.New("platform db down")}
	h.EnforceRuntimeLimits(context.Background())
	if got := liveCapOf(mock); got != 0 {
		t.Errorf("cap %d", got)
	}
}

type failingCapKube struct{ *k8s.MockClient }

func (failingCapKube) ApplyFunctionRuntimeCap(context.Context, string, int64) (bool, error) {
	return false, errors.New("api down")
}

func TestARuntimeThatCannotBeCappedDoesNotStopTheNext(t *testing.T) {
	h, mock := runtimeLimitsHandler(t, features.NewStatic(features.FreeLimits), domain.Free, fixedCaps{}, 0)
	h.k8sClient = failingCapKube{mock}
	h.EnforceRuntimeLimits(context.Background())
	if got := liveCapOf(mock); got != 0 {
		t.Errorf("cap %d", got)
	}
}

func TestEachChangedRuntimeIsFollowedByAPauseBeforeTheNext(t *testing.T) {
	h, mock := runtimeLimitsHandler(t, features.NewStatic(features.FreeLimits), domain.Free, fixedCaps{}, 0)
	store := h.instanceStore.(*inMemoryInstanceStore)
	store.insts["proj_b"] = &domain.DatabaseInstance{ProjectID: "proj_b", Namespace: "ns-b"}
	mock.DenoRuntimes["ns-b"] = true
	mock.DenoSpecs["ns-b"] = k8s.DenoRuntimeSpec{}
	h.runtimeLimitWait = 40 * time.Millisecond
	started := time.Now()
	h.EnforceRuntimeLimits(context.Background())
	if time.Since(started) < h.runtimeLimitWait {
		t.Error("two changed runtimes must be separated by the pause")
	}
	if mock.DenoSpecs["ns-b"].EgressBitsPerSecond != 1_000_000 || liveCapOf(mock) != 1_000_000 {
		t.Error("both runtimes must be capped")
	}
}

func TestAPassStopsWhenItsContextEnds(t *testing.T) {
	h, mock := runtimeLimitsHandler(t, features.NewStatic(features.FreeLimits), domain.Free, fixedCaps{}, 0)
	store := h.instanceStore.(*inMemoryInstanceStore)
	store.insts["proj_b"] = &domain.DatabaseInstance{ProjectID: "proj_b", Namespace: "ns-b"}
	mock.DenoRuntimes["ns-b"] = true
	mock.DenoSpecs["ns-b"] = k8s.DenoRuntimeSpec{}
	h.runtimeLimitWait = time.Hour
	ctx, cancel := context.WithCancel(context.Background())
	go func() { time.Sleep(30 * time.Millisecond); cancel() }()
	h.EnforceRuntimeLimits(ctx)
}

type unreadablePlan struct{}

func (unreadablePlan) ProjectPlanTier(context.Context, string) (domain.TierType, error) {
	return "", errors.New("platform db blip")
}

func TestARuntimeIsLeftAloneWhenItsPlanCannotBeRead(t *testing.T) {
	h, mock := runtimeLimitsHandler(t, features.NewStatic(features.FreeLimits), domain.Standard, fixedCaps{}, 0)
	h.SetFreeLimits(freelimits.New(features.NewStatic(features.FreeLimits), runtimeLimitsTable, unreadablePlan{}))
	h.EnforceRuntimeLimits(context.Background())
	if got := liveCapOf(mock); got != 0 {
		t.Errorf("cap %d: a paid project's runtime must not be rolled to the Free cap on a database blip", got)
	}
}

// A project being deleted whose namespace is confirmed gone has no runtime to cap, and every call into the namespace
// answers Forbidden: the pass leaves it alone. Short of that, and for a live project, it keeps trying and logging.
func TestARuntimeOfADeletedProjectWhoseNamespaceIsGoneIsLeftAlone(t *testing.T) {
	cases := map[string]struct {
		status  domain.ProvisioningStage
		present bool
		capped  bool
	}{
		"deleting, namespace gone":       {domain.StatusDeleting, false, false},
		"deleting, namespace there":      {domain.StatusDeleting, true, true},
		"live project, namespace absent": {domain.StatusActive, false, true},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			h, mock := runtimeLimitsHandler(t, features.NewStatic(features.FreeLimits), domain.Free, fixedCaps{}, 0)
			h.instanceStore.(*inMemoryInstanceStore).insts["proj_a"].Status = string(tc.status)
			if tc.present {
				mock.Namespaces = map[string]bool{runtimeLimitsNS: true}
			}
			h.EnforceRuntimeLimits(context.Background())
			if got := liveCapOf(mock) != 0; got != tc.capped {
				t.Fatalf("capped = %v, want %v", got, tc.capped)
			}
		})
	}
}
