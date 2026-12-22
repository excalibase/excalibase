package main

import (
	"context"
	"errors"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/orgguard"
	"github.com/excalibase/provisioning-poc/internal/s3keys"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
)

func servingFor(status string, suspendedOrgs map[string]bool) (s3KeyServing, *fakestore.Instances) {
	instances := fakestore.NewInstances()
	if status != "" {
		instances.Items["p1"] = &domain.DatabaseInstance{ProjectID: "p1", OrgID: "o1", Status: status}
	}
	guard := orgguard.New(instances, func(context.Context) (map[string]bool, error) { return suspendedOrgs, nil }).WithServingTTL(0)
	return s3KeyServing{guard: guard}, instances
}

// The gateway asks the same question the function runtime asks, so the states
// Studio refuses with 409 are the states the keys are refused in (EXC-1106).
func TestS3KeyServing_AnswersByTheProjectsStatus(t *testing.T) {
	cases := map[string]struct {
		status string
		want   error
	}{
		"active":                  {string(domain.StatusActive), nil},
		"paused keeps its files":  {string(domain.StatusPaused), s3keys.ErrProjectReadOnly},
		"pending deletion":        {string(domain.StatusPendingDeletion), s3keys.ErrProjectNotServing},
		"deleting":                {string(domain.StatusDeleting), s3keys.ErrProjectNotServing},
		"backups pending delete":  {string(domain.StatusBackupsPendingDelete), s3keys.ErrProjectNotServing},
		"restoring":               {string(domain.StatusRestoring), s3keys.ErrProjectNotServing},
		"purged, no row any more": {"", s3keys.ErrProjectNotServing},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			serving, _ := servingFor(c.status, nil)
			if err := serving.CheckServing(context.Background(), "p1"); !errors.Is(err, c.want) || (c.want == nil && err != nil) {
				t.Fatalf("got %v, want %v", err, c.want)
			}
		})
	}
}

func TestS3KeyServing_ASuspendedOwnerAndAnUnreadableProjectAreTold(t *testing.T) {
	serving, _ := servingFor(string(domain.StatusActive), map[string]bool{"o1": true})
	if err := serving.CheckServing(context.Background(), "p1"); !errors.Is(err, s3keys.ErrOwnerSuspended) {
		t.Fatalf("suspended: %v", err)
	}
	serving, _ = servingFor(string(domain.StatusActive), nil)
	serving.guard = orgguard.New(failingInstances{}, func(context.Context) (map[string]bool, error) { return nil, nil }).WithServingTTL(0)
	err := serving.CheckServing(context.Background(), "p1")
	if err == nil || errors.Is(err, s3keys.ErrProjectNotServing) || errors.Is(err, s3keys.ErrOwnerSuspended) {
		t.Fatalf("an unreadable project must surface as an outage, got %v", err)
	}
}

type failingInstances struct{ *fakestore.Instances }

func (failingInstances) FindByProjectID(string) (*domain.DatabaseInstance, error) {
	return nil, errors.New("db down")
}

// Studio's storage routes refuse only a project under teardown (IsNotServable), so reads follow that rule. A key
// changes data only while the project is ACTIVE: in PAUSING a deleted project's key kept writing for a minute
// before PENDING_DELETION (EXC-1106).
func TestS3KeyServing_OnlyALiveProjectTakesWrites(t *testing.T) {
	for _, status := range []domain.ProvisioningStage{
		domain.StatusPausing, domain.StatusPaused, domain.StageFailed,
	} {
		t.Run(string(status), func(t *testing.T) {
			serving, _ := servingFor(string(status), nil)
			if err := serving.CheckServing(context.Background(), "p1"); !errors.Is(err, s3keys.ErrProjectReadOnly) {
				t.Fatalf("got %v, want read-only", err)
			}
		})
	}
	// The project is live in these, and a plan change must not break uploads (lead decision on EXC-1106).
	for _, status := range []domain.ProvisioningStage{domain.StatusActive, domain.StatusUpgrading, domain.StatusResuming} {
		serving, _ := servingFor(string(status), nil)
		if err := serving.CheckServing(context.Background(), "p1"); err != nil {
			t.Fatalf("%s must keep serving writes: %v", status, err)
		}
	}
}

// A project container has no status of its own on the guard; it must keep serving as before.
func TestS3KeyServing_AContainerIsNotMistakenForAPausedProject(t *testing.T) {
	const containerID = "prj-aaaaaaaaaaaa"
	projects := fakestore.NewProjects()
	err := projects.WithV2Writer(context.Background(), func(w storage.ProjectWriter) error {
		return w.CreateProject(context.Background(), &domain.Project{ID: containerID, OrgID: "o1", OwnerID: "creator", Name: "shop"})
	})
	if err != nil {
		t.Fatal(err)
	}
	guard := orgguard.New(fakestore.NewInstances(), func(context.Context) (map[string]bool, error) { return nil, nil }).
		WithServingTTL(0).WithContainers(projects)
	if err := (s3KeyServing{guard: guard}).CheckServing(context.Background(), containerID); err != nil {
		t.Fatalf("a container must serve: %v", err)
	}
}
