package main

import (
	"context"
	"errors"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/orgguard"
	"github.com/excalibase/provisioning-poc/internal/s3keys"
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
		"paused keeps its files":  {string(domain.StatusPaused), nil},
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
