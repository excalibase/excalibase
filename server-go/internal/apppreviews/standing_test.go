package apppreviews_test

import (
	"context"
	"errors"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/apppreviews"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/orgguard"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
)

const (
	standingDatabase  = "proj-db"
	standingContainer = "prj-aaaaaaaaaaaa"
)

type standingFixture struct {
	instances *fakestore.Instances
	projects  *fakestore.Projects
	suspended map[string]bool
}

func newStandingFixture(t *testing.T) *standingFixture {
	t.Helper()
	f := &standingFixture{instances: fakestore.NewInstances(), projects: fakestore.NewProjects(), suspended: map[string]bool{}}
	if err := f.instances.Create(&domain.DatabaseInstance{ProjectID: standingDatabase, OrgID: "o1", OwnerID: "u1", Status: string(domain.StatusActive)}); err != nil {
		t.Fatal(err)
	}
	err := f.projects.WithV2Writer(context.Background(), func(w storage.ProjectWriter) error {
		return w.CreateProject(context.Background(), &domain.Project{ID: standingContainer, OrgID: "o1", OwnerID: "u1", Status: domain.ProjectActive})
	})
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *standingFixture) standing() apppreviews.ProjectStanding {
	guard := orgguard.New(f.instances, func(context.Context) (map[string]bool, error) { return f.suspended, nil }).
		WithServingTTL(0).WithContainers(f.projects)
	return apppreviews.NewProjectStanding(guard, f.instances, f.projects)
}

func TestProjectStanding_ServesAnActiveProjectOfEitherKind(t *testing.T) {
	standing := newStandingFixture(t).standing()
	for _, id := range []string{standingDatabase, standingContainer, "proj-unknown"} {
		if serving, err := standing.Serving(context.Background(), id); err != nil || !serving {
			t.Errorf("%s: serving %v, %v", id, serving, err)
		}
	}
}

func TestProjectStanding_RefusesASuspendedOrg(t *testing.T) {
	f := newStandingFixture(t)
	f.suspended["o1"] = true
	for _, id := range []string{standingDatabase, standingContainer} {
		if serving, err := f.standing().Serving(context.Background(), id); err != nil || serving {
			t.Errorf("%s: serving %v, %v, want refused", id, serving, err)
		}
	}
}

func TestProjectStanding_RefusesAProjectInItsDeletionGraceOrBeingDeleted(t *testing.T) {
	for _, status := range []domain.ProvisioningStage{domain.StatusPendingDeletion, domain.StatusDeleting, domain.StatusRestoring} {
		f := newStandingFixture(t)
		f.instances.Items[standingDatabase].Status = string(status)
		if serving, err := f.standing().Serving(context.Background(), standingDatabase); err != nil || serving {
			t.Errorf("database project %s: serving %v, %v", status, serving, err)
		}
	}
	for _, status := range []domain.ProjectStatus{domain.ProjectPendingDeletion, domain.ProjectDeleting, domain.ProjectDeleted} {
		f := newStandingFixture(t)
		err := f.projects.WithV2Writer(context.Background(), func(w storage.ProjectWriter) error {
			return w.UpdateProject(context.Background(), &domain.Project{ID: standingContainer, OrgID: "o1", OwnerID: "u1", Status: status})
		})
		if err != nil {
			t.Fatal(err)
		}
		if serving, err := f.standing().Serving(context.Background(), standingContainer); err != nil || serving {
			t.Errorf("container %s: serving %v, %v", status, serving, err)
		}
	}
}

func TestProjectStanding_AnUnreadableProjectRefusesWithTheError(t *testing.T) {
	f := newStandingFixture(t)
	f.instances.Err = errors.New("db down")
	if serving, err := f.standing().Serving(context.Background(), standingDatabase); err == nil || serving {
		t.Fatalf("serving %v, %v: an unreadable project must refuse", serving, err)
	}
}
