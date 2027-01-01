//go:build integration

package service

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/orgguard"
)

// slipRouter runs something between the release's look and its opening.
type slipRouter struct {
	mu     sync.Mutex
	open   bool
	before func()
}

func (r *slipRouter) UnrouteProjectSites(context.Context, string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.open = false
	return nil
}
func (r *slipRouter) RouteProjectSites(context.Context, string) error {
	if f := r.before; f != nil {
		r.before = nil
		f()
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.open = true
	return nil
}

// The deletion is asked for between the release's look and its opening: sites first, then the function runtime.
func TestAReleaseBesideADeletionEndsClosed(t *testing.T) {
	ctx := context.Background()
	lab := newCancelledAccountLab(t)
	lab.backups.outcome = backupStatusCompleted
	if _, err := lab.pg.DB().Exec(`DELETE FROM account_deletions`); err != nil {
		t.Fatal(err)
	}
	if _, err := lab.pg.DB().Exec(`UPDATE users SET active = true`); err != nil {
		t.Fatal(err)
	}
	claims := NewAdvisoryOperationClaimer(lab.pg.LifecycleLock)
	lab.svc.SetOperationClaimer(claims)
	lab.pauses.claimer = claims
	router := &slipRouter{}
	lab.svc.SetSiteRouter(router)
	guard := orgguard.New(lab.pg, func(context.Context) (map[string]bool, error) { return map[string]bool{}, nil })
	sites := NewSuspendedSites(router, lab.pg, guard, claims)
	var delErr error
	router.before = func() { _, delErr = lab.svc.ScheduleDeletion(ctx, graceProject, DeprovisionOptions{}) }
	relErr := sites.Restore(ctx, graceProject)
	t.Logf("delete during the release: %v; release: %v", delErr, relErr)
	if delErr != nil { // told "busy": the customer clicks again
		if _, err := lab.svc.ScheduleDeletion(ctx, graceProject, DeprovisionOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	row, _ := lab.pg.FindByProjectID(graceProject)
	if row.Status != string(domain.StatusPendingDeletion) || router.open {
		t.Fatalf("status %s, sites open %t", row.Status, router.open)
	}
	if err := lab.svc.CancelDeletion(ctx, graceProject); err != nil || !router.open {
		t.Fatalf("cancel: %v, sites open %t", err, router.open)
	}
}

// slipRuntime runs something between the release's look and the start of the function runtime.
type slipRuntime struct {
	running bool
	before  func()
}

func (r *slipRuntime) SuspendProjectWorkloads(context.Context, string) error {
	r.running = false
	return nil
}

func (r *slipRuntime) RestartFunctionRuntime(context.Context, string) error {
	if f := r.before; f != nil {
		r.before = nil
		f()
	}
	r.running = true
	return nil
}

func TestTheFunctionRuntimesReleaseHoldsTheProjectAgainstADelete(t *testing.T) {
	ctx := context.Background()
	lab := newCancelledAccountLab(t)
	claims := NewAdvisoryOperationClaimer(lab.pg.LifecycleLock)
	lab.svc.SetOperationClaimer(claims)
	lab.pauses.claimer = claims
	runtime := &slipRuntime{}
	guard := orgguard.New(lab.pg, func(context.Context) (map[string]bool, error) { return map[string]bool{}, nil })
	if _, err := lab.pg.DB().Exec(`DELETE FROM account_deletions`); err != nil {
		t.Fatal(err)
	}
	if _, err := lab.pg.DB().Exec(`UPDATE users SET active = true`); err != nil {
		t.Fatal(err)
	}
	var delErr error
	runtime.before = func() { _, delErr = lab.svc.ScheduleDeletion(ctx, graceProject, DeprovisionOptions{}) }
	if err := NewSuspendedWorkloads(runtime, lab.pg, guard, claims).Restore(ctx, graceProject); err != nil || !runtime.running {
		t.Fatalf("release: %v", err)
	}
	if !errors.Is(delErr, ErrProjectOperationRunning) {
		t.Fatalf("a delete went ahead beside the release: %v", delErr)
	}
}
