package service

import (
	"context"
	"errors"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// runtimeState follows a project's function runtime through stops and restarts.
type runtimeState struct {
	*recordingStopper
	running   bool
	onRestart func()
	// boundedStops records, per stop, whether it was given a deadline.
	boundedStops []bool
}

func (r *runtimeState) StopProjectWorkloads(ctx context.Context, projectID string) error {
	r.running = false
	_, bounded := ctx.Deadline()
	r.boundedStops = append(r.boundedStops, bounded)
	return r.recordingStopper.StopProjectWorkloads(ctx, projectID)
}

func (r *runtimeState) RestartFunctionRuntime(ctx context.Context, projectID string) error {
	r.running = true
	if r.onRestart != nil {
		r.onRestart()
	}
	return r.recordingStopper.RestartFunctionRuntime(ctx, projectID)
}

func newLimitedCancel(t *testing.T) (*graceHarness, *runtimeState, *recordingSiteRouter) {
	t.Helper()
	h, router := newSiteRoutingGrace(t)
	runtime := &runtimeState{recordingStopper: &recordingStopper{pauser: h.pauser}}
	h.svc.SetProjectWorkloadStopper(runtime)
	if _, err := h.svc.ScheduleDeletion(context.Background(), graceProject, DeprovisionOptions{}); err != nil {
		t.Fatalf("ScheduleDeletion: %v", err)
	}
	return h, runtime, router
}

func (h *graceHarness) takeTheLastSlot(t *testing.T) {
	t.Helper()
	if _, err := h.svc.Provision(context.Background(), domain.ProvisioningRequest{
		PostgresVersion: "17", ProjectName: "replacement", OrgID: "org1", DBType: domain.PostgreSQL,
	}); err != nil {
		t.Fatal(err)
	}
}

func assertStillScheduledAndDark(t *testing.T, h *graceHarness, runtime *runtimeState, router *recordingSiteRouter, err error) {
	t.Helper()
	var limitErr *RestoreProjectLimitError
	if !errors.As(err, &limitErr) || !errors.Is(err, storage.ErrOrgProjectLimitReached) {
		t.Fatalf("got %v, want the plan refusal", err)
	}
	if runtime.running {
		t.Fatalf("restarts %v stops %v: the function runtime of a still-scheduled project must not run", runtime.restarts, runtime.stops)
	}
	routedSinceSchedule := len(router.routed)
	unroutedAfterRoute := len(router.unrouted) - 2
	if routedSinceSchedule > unroutedAfterRoute {
		t.Fatalf("routed %v unrouted %v: the sites of a still-scheduled project must not be served", router.routed, router.unrouted)
	}
	if h.row(t).Status != string(domain.StatusPendingDeletion) {
		t.Fatalf("status = %s, want still PENDING_DELETION", h.row(t).Status)
	}
}

// A project at its plan limit must not get its functions back by calling cancel.
func TestCancelDeletionAtThePlanLimitLeavesTheRuntimeStoppedAndTheSitesOffline(t *testing.T) {
	h, runtime, router := newLimitedCancel(t)
	h.takeTheLastSlot(t)

	err := h.svc.CancelDeletion(context.Background(), graceProject)

	assertStillScheduledAndDark(t, h, runtime, router, err)
	if len(runtime.restarts) != 0 || len(router.routed) != 0 {
		t.Fatalf("restarts %v routed %v: a cancel the plan refuses starts nothing", runtime.restarts, router.routed)
	}
}

// The last slot taken between the early check and the write: the write refuses, and the runtime stops again.
func TestCancelDeletionRefusedAtTheWriteStopsTheRuntimeAgain(t *testing.T) {
	h, runtime, router := newLimitedCancel(t)
	runtime.onRestart = func() { h.takeTheLastSlot(t) }

	err := h.svc.CancelDeletion(context.Background(), graceProject)

	assertStillScheduledAndDark(t, h, runtime, router, err)
}

// A cancel whose sites cannot be served again fails for a retry: the runtime it restarted stops again.
func TestCancelDeletionWhoseSitesCannotBeRoutedStopsTheRuntimeAgain(t *testing.T) {
	h, runtime, router := newLimitedCancel(t)
	routeErr := errors.New("kv down")
	router.routeErr = routeErr

	if err := h.svc.CancelDeletion(context.Background(), graceProject); !errors.Is(err, routeErr) {
		t.Fatalf("err = %v, want the routing failure reported", err)
	}
	if runtime.running {
		t.Fatalf("restarts %v stops %v: the function runtime of a still-scheduled project must not run", runtime.restarts, runtime.stops)
	}
	if len(router.unrouted) != 3 {
		t.Fatalf("unrouted %v, want the sites taken offline again after the failed route", router.unrouted)
	}
	if h.row(t).Status != string(domain.StatusPendingDeletion) {
		t.Fatalf("status = %s, want still PENDING_DELETION", h.row(t).Status)
	}
}

// The take-back runs under the project's lifecycle lock, so its stop is bounded.
func TestCancelDeletionTakeBackStopIsBounded(t *testing.T) {
	h, runtime, router := newLimitedCancel(t)
	router.routeErr = errors.New("kv down")
	before := len(runtime.boundedStops)

	_ = h.svc.CancelDeletion(context.Background(), graceProject)

	if len(runtime.boundedStops) != before+1 || !runtime.boundedStops[before] {
		t.Fatalf("stops bounded %v, want the take-back's stop given a deadline", runtime.boundedStops[before:])
	}
}
