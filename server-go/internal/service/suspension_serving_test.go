package service

import (
	"context"
	"errors"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/orgguard"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
)

type recordingEndpoints struct{ withdrawn, published []string }

func (r *recordingEndpoints) Withdraw(_ context.Context, inst *domain.DatabaseInstance) error {
	r.withdrawn = append(r.withdrawn, inst.ProjectID)
	return nil
}
func (r *recordingEndpoints) Publish(_ context.Context, inst *domain.DatabaseInstance) error {
	r.published = append(r.published, inst.ProjectID)
	return nil
}
func (r *recordingEndpoints) Release(context.Context, *domain.DatabaseInstance) error { return nil }

func TestSuspendedEndpoints_ClosesThePortAndPublishesItOnRestore(t *testing.T) {
	instances := fakestore.NewInstances()
	instances.Items["live"] = &domain.DatabaseInstance{ProjectID: "live", Status: string(domain.StatusActive)}
	instances.Items["asleep"] = &domain.DatabaseInstance{ProjectID: "asleep", Status: string(domain.StatusPaused)}
	endpoints := &recordingEndpoints{}
	step := NewSuspendedEndpoints(instances, endpoints, nil, nil)
	ctx := context.Background()

	for _, id := range []string{"live", "asleep", "unknown"} {
		if err := step.Stop(ctx, id); err != nil {
			t.Fatalf("Stop %s: %v", id, err)
		}
		if err := step.Restore(ctx, id); err != nil {
			t.Fatalf("Restore %s: %v", id, err)
		}
	}
	if len(endpoints.withdrawn) != 2 {
		t.Fatalf("withdrawn = %v, want both known projects closed", endpoints.withdrawn)
	}
	if len(endpoints.published) != 1 || endpoints.published[0] != "live" {
		t.Fatalf("published = %v, want only the running project: a paused one comes back with its resume", endpoints.published)
	}
}

type recordingWorkloads struct{ stopped, restarted []string }

func (r *recordingWorkloads) SuspendProjectWorkloads(_ context.Context, id string) error {
	r.stopped = append(r.stopped, id)
	return errors.New("pods did not drain")
}
func (r *recordingWorkloads) RestartFunctionRuntime(_ context.Context, id string) error {
	r.restarted = append(r.restarted, id)
	return nil
}

func TestSuspendedWorkloads_StopAndRestartTheFunctionRuntime(t *testing.T) {
	workloads := &recordingWorkloads{}
	instances := fakestore.NewInstances()
	instances.Items["p1"] = &domain.DatabaseInstance{ProjectID: "p1", OrgID: "o", Status: string(domain.StatusActive)}
	step := NewSuspendedWorkloads(workloads, instances, nil, nil)
	if err := step.Stop(context.Background(), "p1"); err == nil {
		t.Fatal("a stop that failed must say so")
	}
	if err := step.Restore(context.Background(), "p1"); err != nil {
		t.Fatal(err)
	}
	if len(workloads.stopped) != 1 || len(workloads.restarted) != 1 {
		t.Fatalf("stopped %v restarted %v", workloads.stopped, workloads.restarted)
	}
}

type recordingRouter struct{ routed, unrouted []string }

func (r *recordingRouter) UnrouteProjectSites(_ context.Context, id string) error {
	r.unrouted = append(r.unrouted, id)
	return nil
}
func (r *recordingRouter) RouteProjectSites(_ context.Context, id string) error {
	r.routed = append(r.routed, id)
	return nil
}

// An unsuspend brings back only what may serve now: not a project awaiting
// deletion or in teardown or restore, and not one whose org owner is still
// suspended. The admin's override must not lift either.
func TestUnsuspendRestoresOnlyWhatMayServe(t *testing.T) {
	instances := fakestore.NewInstances()
	for id, inst := range map[string]*domain.DatabaseInstance{
		"fine":     {ProjectID: "fine", OrgID: "o-fine", Status: string(domain.StatusActive)},
		"pending":  {ProjectID: "pending", OrgID: "o-fine", Status: string(domain.StatusPendingDeletion)},
		"deleting": {ProjectID: "deleting", OrgID: "o-fine", Status: string(domain.StatusDeleting)},
		"restore":  {ProjectID: "restore", OrgID: "o-fine", Status: string(domain.StatusRestoring)},
		"held":     {ProjectID: "held", OrgID: "o-still", Status: string(domain.StatusActive)},
	} {
		instances.Items[id] = inst
	}
	guard := orgguard.New(instances, func(context.Context) (map[string]bool, error) {
		return map[string]bool{"o-still": true}, nil
	})
	admin := orgguard.WithPlatformOverride(context.Background())

	router, workloads, endpoints := &recordingRouter{}, &recordingWorkloads{}, &recordingEndpoints{}
	steps := []interface {
		Restore(context.Context, string) error
	}{NewSuspendedSites(router, instances, guard, nil), NewSuspendedWorkloads(workloads, instances, guard, nil), NewSuspendedEndpoints(instances, endpoints, guard, nil)}
	for _, id := range []string{"fine", "pending", "deleting", "restore", "held", "unknown"} {
		for _, step := range steps {
			// a project under restore is "later", not "never" (EXC-1441)
			var want error
			if id == "restore" {
				want = apphost.ErrProjectNotYet
			}
			if err := step.Restore(admin, id); !errors.Is(err, want) {
				t.Fatalf("Restore %s = %v, want %v", id, err, want)
			}
		}
	}
	for name, got := range map[string][]string{"sites": router.routed, "function runtime": workloads.restarted, "ports": endpoints.published} {
		if len(got) != 1 || got[0] != "fine" {
			t.Errorf("%s restored %v, want only the project that may serve", name, got)
		}
	}
}

func TestUnsuspendRestoreFailsWhenTheStandingCannotBeRead(t *testing.T) {
	instances := fakestore.NewInstances()
	instances.Items["p"] = &domain.DatabaseInstance{ProjectID: "p", OrgID: "o", Status: string(domain.StatusActive)}
	guard := orgguard.New(instances, func(context.Context) (map[string]bool, error) { return nil, errors.New("db down") })
	router := &recordingRouter{}
	if err := NewSuspendedSites(router, instances, guard, nil).Restore(context.Background(), "p"); err == nil || len(router.routed) != 0 {
		t.Fatalf("err = %v, routed %v: an unreadable standing must not restore", err, router.routed)
	}
}

// An unsuspend publishes under the same per-project lease an isolation holds,
// so it cannot write the AAAA after the isolation's clear.
func TestSuspendedEndpoints_RestoreSerializesWithAnInFlightIsolation(t *testing.T) {
	instances := fakestore.NewInstances()
	instances.Items["live"] = &domain.DatabaseInstance{ProjectID: "live", Status: string(domain.StatusActive)}
	endpoints := &recordingEndpoints{}
	claimer := NewInProcessOperationClaimer()
	step := NewSuspendedEndpoints(instances, endpoints, nil, claimer)
	release, claimed, err := claimer.Claim(context.Background(), "live", OperationIsolation)
	if err != nil || !claimed {
		t.Fatalf("setup claim: %v %v", claimed, err)
	}
	if err := step.Restore(context.Background(), "live"); !errors.Is(err, ErrProjectOperationRunning) {
		t.Fatalf("Restore during an isolation = %v, want ErrProjectOperationRunning", err)
	}
	if len(endpoints.published) != 0 {
		t.Fatalf("published %v while an isolation was in flight", endpoints.published)
	}
	release()
	if err := step.Restore(context.Background(), "live"); err != nil || len(endpoints.published) != 1 {
		t.Fatalf("after the isolation: %v, published %v", err, endpoints.published)
	}
	if _, claimed, _ := claimer.Claim(context.Background(), "live", OperationIsolation); !claimed {
		t.Fatal("Restore must give the lease back")
	}
}

// onClaimClaimer runs a hook as the lease is taken, standing for whatever
// happens to the project while another operation holds it.
type onClaimClaimer struct {
	inner ProjectOperationClaimer
	hook  func()
	ops   []ProjectOperation
}

func (c *onClaimClaimer) Claim(ctx context.Context, projectID string, op ProjectOperation) (func(), bool, error) {
	c.ops = append(c.ops, op)
	release, claimed, err := c.inner.Claim(ctx, projectID, op)
	if c.hook != nil {
		c.hook()
	}
	return release, claimed, err
}

// The status the publish acts on is read under the lease, not before it.
func TestSuspendedEndpoints_RestoreReadsTheStatusAfterTheLease(t *testing.T) {
	instances := fakestore.NewInstances()
	instances.Items["live"] = &domain.DatabaseInstance{ProjectID: "live", Status: string(domain.StatusActive)}
	endpoints := &recordingEndpoints{}
	claimer := &onClaimClaimer{inner: NewInProcessOperationClaimer(), hook: func() {
		instances.Items["live"].Status = string(domain.StatusPaused)
	}}
	step := NewSuspendedEndpoints(instances, endpoints, nil, claimer)
	if err := step.Restore(context.Background(), "live"); err != nil {
		t.Fatal(err)
	}
	if len(endpoints.published) != 0 {
		t.Fatalf("published %v for a project that paused while the lease was taken", endpoints.published)
	}
}

// A project that is not running has nothing to publish, so a busy lease on it
// is no serving failure for the admin to chase.
func TestSuspendedEndpoints_ARestoreOfAPausedProjectIgnoresABusyLease(t *testing.T) {
	instances := fakestore.NewInstances()
	instances.Items["asleep"] = &domain.DatabaseInstance{ProjectID: "asleep", Status: string(domain.StatusPaused)}
	endpoints := &recordingEndpoints{}
	claimer := NewInProcessOperationClaimer()
	step := NewSuspendedEndpoints(instances, endpoints, nil, claimer)
	release, claimed, err := claimer.Claim(context.Background(), "asleep", OperationPause)
	if err != nil || !claimed {
		t.Fatalf("setup claim: %v %v", claimed, err)
	}
	defer release()
	if err := step.Restore(context.Background(), "asleep"); err != nil {
		t.Fatalf("a paused project reported %v", err)
	}
	if len(endpoints.published) != 0 {
		t.Fatalf("published %v", endpoints.published)
	}
}

// A port is published only for a running database; one that is on its way to another state is asked again later.
func TestUnsuspendPublishesNoPortWhileTheProjectChanges(t *testing.T) {
	for _, status := range []domain.ProvisioningStage{domain.StatusPausing, domain.StatusResuming, domain.StatusUpgrading, domain.StatusPaused} {
		instances := fakestore.NewInstances()
		instances.Items["p"] = &domain.DatabaseInstance{ProjectID: "p", Status: string(status)}
		endpoints := &recordingEndpoints{}
		err := NewSuspendedEndpoints(instances, endpoints, nil, nil).Restore(context.Background(), "p")
		var want error
		if status != domain.StatusPaused {
			want = apphost.ErrProjectNotYet
		}
		if !errors.Is(err, want) || len(endpoints.published) != 0 {
			t.Errorf("%s: err = %v, published %v", status, err, endpoints.published)
		}
	}
}
