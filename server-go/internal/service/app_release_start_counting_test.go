package service

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"testing/synctest"
	"time"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/storagebudget"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
)

func TestWhatCountsAsAFailedStart(t *testing.T) {
	release := apphost.ForRelease(context.Background())
	// Only what the customer ends by a change of plan or disk is a refusal; a disk job that failed is ours.
	for err, want := range map[error]bool{ErrAppOverPlan: true, ErrAppDiskUsageAbovePlan: true, apphost.ErrDiskAbovePlan: true,
		storagebudget.ErrExceeded: true, k8s.ErrAppDiskJob: false, k8s.ErrAppRollout: false, k8s.ErrAppNotPaused: false, k8s.ErrAppNotDeployed: false} {
		if got := errors.Is(markFailedStart(release, fmt.Errorf("start: %w", err)), apphost.ErrStartRefused); got != want {
			t.Errorf("%v is refused = %v, want %v", err, got, want)
		}
	}
	for err, want := range map[error]bool{
		k8s.ErrAppRollout: true, k8s.ErrAppNotPaused: true, k8s.ErrAppNotDeployed: false, ErrAppOverPlan: true, k8s.ErrAppDiskJob: true,
		ErrAppDeployStarting: false, ErrAppCapacity: false, ErrOrgTierUnresolved: false, ErrAppNoSandboxNode: false,
		apphost.ErrProjectNotYet: false, ErrProjectOperationRunning: false, errors.New("connection refused"): false,
	} {
		got := markFailedStart(release, fmt.Errorf("start: %w", err))
		if errors.Is(got, apphost.ErrStartFailed) != want || !errors.Is(got, err) {
			t.Errorf("%v counts = %v, want %v", err, !want, want)
		}
		if errors.Is(markFailedStart(context.Background(), err), apphost.ErrStartFailed) {
			t.Errorf("%v: an owner's own start is marked", err)
		}
	}
	if !errors.Is(markFailedStart(release, k8s.ErrAppNotDeployed), apphost.ErrNothingToStart) || errors.Is(markFailedStart(context.Background(), k8s.ErrAppNotDeployed), apphost.ErrNothingToStart) {
		t.Error("an app without a workload: a release owes it nothing, and its owner's own start says so as before")
	}
	if markFailedStart(release, nil) != nil {
		t.Error("a start that worked is marked")
	}
}

// Only a release's start of an app that already reads FAILED is short, and it ends before a waiting deploy gives up.
func TestALaterStartHoldsTheAppShorterThanADeployWaits(t *testing.T) {
	s := &AppDeployService{timeout: defaultAppRolloutTimeout}
	release := apphost.ForRelease(context.Background())
	if got := s.rolloutWait(release, apphost.StatusFailed); got >= defaultDeployLeaseWait {
		t.Errorf("a later start holds the app %s, a deploy waits %s", got, defaultDeployLeaseWait)
	}
	for _, got := range []time.Duration{s.rolloutWait(release, apphost.StatusStopped), s.rolloutWait(context.Background(), apphost.StatusFailed)} {
		if got != defaultAppRolloutTimeout {
			t.Errorf("a first or an owner's start waits %s", got)
		}
	}
}

// hangs answers nothing before its context ends, as a router, a cluster and a database endpoint that hang do.
type hangs struct{}

func (hangs) wait(ctx context.Context) error                                { <-ctx.Done(); return ctx.Err() }
func (h hangs) UnrouteProjectSites(ctx context.Context, _ string) error     { return h.wait(ctx) }
func (h hangs) RouteProjectSites(ctx context.Context, _ string) error       { return h.wait(ctx) }
func (h hangs) SuspendProjectWorkloads(ctx context.Context, _ string) error { return h.wait(ctx) }
func (h hangs) RestartFunctionRuntime(ctx context.Context, _ string) error  { return h.wait(ctx) }
func (h hangs) Withdraw(ctx context.Context, _ *domain.DatabaseInstance) error {
	return h.wait(ctx)
}
func (h hangs) Publish(ctx context.Context, _ *domain.DatabaseInstance) error { return h.wait(ctx) }
func (h hangs) Release(ctx context.Context, _ *domain.DatabaseInstance) error { return h.wait(ctx) }

// No step hides its context from what it calls: 7 minutes after a click none of its steps can land any more, which is
// why the row of a newer click may go after 8.
func TestEveryStepEndsWithItsContext(t *testing.T) {
	instances := fakestore.NewInstances()
	instances.Items["p"] = &domain.DatabaseInstance{ProjectID: "p", OrgID: "o", Status: string(domain.StatusActive)}
	for _, step := range []interface {
		Name() string
		Stop(context.Context, string) error
		Restore(context.Context, string) error
	}{NewSuspendedSites(hangs{}, instances, nil, nil), NewSuspendedWorkloads(hangs{}, instances, nil, nil), NewSuspendedEndpoints(instances, hangs{}, nil, nil)} {
		for name, do := range map[string]func(context.Context, string) error{"stop": step.Stop, "restore": step.Restore} {
			t.Run(name+" "+step.Name(), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					ctx, cancel := context.WithTimeout(context.Background(), 7*time.Minute)
					defer cancel()
					began := time.Now()
					err := do(ctx, "p")
					if took := time.Since(began); err == nil || took != 7*time.Minute {
						t.Errorf("ended after %s with %v", took, err)
					}
				})
			})
		}
	}
}
