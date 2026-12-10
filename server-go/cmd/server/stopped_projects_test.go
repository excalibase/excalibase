package main

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
)

type fakeHolder struct {
	held []string
	told map[string]string
}

func (f *fakeHolder) HeldProjects() []string { return f.held }

func (f *fakeHolder) ProjectStatusChanged(projectID, status string) { f.told[projectID] = status }

func TestDropStoppedProjectsTellsEveryHolderTheStoredStatus(t *testing.T) {
	instances := fakestore.NewInstances()
	instances.Items["paused"] = &domain.DatabaseInstance{ProjectID: "paused", Status: string(domain.StatusPaused)}
	pools := &fakeHolder{held: []string{"paused", "gone"}, told: map[string]string{}}
	browser := &fakeHolder{held: []string{"paused"}, told: map[string]string{}}
	dropStoppedProjects(context.Background(), instances, []connectionHolder{pools, browser})
	if pools.told["paused"] != string(domain.StatusPaused) || pools.told["gone"] != string(domain.StatusDeleting) {
		t.Errorf("pools told %v", pools.told)
	}
	if browser.told["paused"] != string(domain.StatusPaused) {
		t.Errorf("schema browser told %v", browser.told)
	}
}

type unreadableInstances struct{ *fakestore.Instances }

func (unreadableInstances) FindByProjectID(string) (*domain.DatabaseInstance, error) {
	return nil, errors.New("db down")
}

func TestDropStoppedProjectsKeepsConnectionsWhenTheStatusCannotBeRead(t *testing.T) {
	holder := &fakeHolder{held: []string{"p1"}, told: map[string]string{}}
	dropStoppedProjects(context.Background(), unreadableInstances{fakestore.NewInstances()}, []connectionHolder{holder})
	if len(holder.told) != 0 {
		t.Fatalf("told %v on an unreadable status", holder.told)
	}
}

// stuckInstances never answers for "stuck" and fails for "broken".
type stuckInstances struct{ *fakestore.Instances }

func (s stuckInstances) FindByProjectIDContext(ctx context.Context, id string) (*domain.DatabaseInstance, error) {
	switch id {
	case "stuck":
		<-ctx.Done()
		return nil, ctx.Err()
	case "broken":
		return nil, errors.New("db down")
	}
	return s.FindByProjectID(id)
}

// EXC-916 review: a read that hangs or fails holds up neither the sweep nor the
// projects after it.
func TestDropStoppedProjectsGoesOnPastAReadThatHangsOrFails(t *testing.T) {
	restore := stoppedProjectReadTimeout
	stoppedProjectReadTimeout = 20 * time.Millisecond
	t.Cleanup(func() { stoppedProjectReadTimeout = restore })
	instances := stuckInstances{fakestore.NewInstances()}
	instances.Items["paused"] = &domain.DatabaseInstance{ProjectID: "paused", Status: string(domain.StatusPaused)}
	holder := &fakeHolder{held: []string{"stuck", "broken", "paused"}, told: map[string]string{}}
	done := make(chan struct{})
	go func() {
		dropStoppedProjects(context.Background(), instances, []connectionHolder{holder})
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the sweep hung on a read that never answers")
	}
	if len(holder.told) != 1 || holder.told["paused"] != string(domain.StatusPaused) {
		t.Fatalf("told %v, want only the paused project", holder.told)
	}
}

func TestLimitsAreSharedOutBetweenReplicas(t *testing.T) {
	got := []int{shareOfLimit(100, 1), shareOfLimit(100, 2), shareOfLimit(5, 2), shareOfLimit(1, 2)}
	if want := []int{100, 50, 2, 1}; !slices.Equal(got, want) {
		t.Fatalf("shares %v, want %v", got, want)
	}
}

func TestSchedulerLimitsAreSharedOutBetweenReplicas(t *testing.T) {
	cfg := config.AppConfig{SchedulerProjectConcurrency: 4, SchedulerGlobalConcurrency: 32, ProvisioningReplicas: 2}
	if got := schedulerLimits(cfg); got.ProjectConcurrency != 2 || got.GlobalConcurrency != 16 {
		t.Errorf("every replica sweeps: project %d global %d, want 2 and 16", got.ProjectConcurrency, got.GlobalConcurrency)
	}
	// The due-work table leases a project's tasks to one replica at a time.
	cfg.DueWorkEnabled = true
	if got := schedulerLimits(cfg); got.ProjectConcurrency != 4 || got.GlobalConcurrency != 16 {
		t.Errorf("due work: project %d global %d, want 4 and 16", got.ProjectConcurrency, got.GlobalConcurrency)
	}
	if got := schedulerLimits(config.AppConfig{SchedulerProjectConcurrency: 4, SchedulerGlobalConcurrency: 32, ProvisioningReplicas: 1}); got.ProjectConcurrency != 4 || got.GlobalConcurrency != 32 {
		t.Errorf("one replica: project %d global %d, want its own limits", got.ProjectConcurrency, got.GlobalConcurrency)
	}
}
