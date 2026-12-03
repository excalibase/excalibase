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

type brokenContainers struct{}

func (brokenContainers) FindProject(context.Context, string) (*domain.Project, error) {
	return nil, errors.New("db down")
}

// The suspension check passes on a healthy store; it is the project's own status read that fails, and that must refuse.
func TestProjectStanding_AnUnreadableProjectRefusesWithTheError(t *testing.T) {
	f := newStandingFixture(t)
	guard := orgguard.New(f.instances, func(context.Context) (map[string]bool, error) { return nil, nil }).WithServingTTL(0).WithContainers(f.projects)
	broken := fakestore.NewInstances()
	broken.Err = errors.New("db down")
	standing := apppreviews.NewProjectStanding(guard, broken, brokenContainers{})
	for _, id := range []string{standingDatabase, standingContainer} {
		if serving, err := standing.Serving(context.Background(), id); err == nil || serving {
			t.Errorf("%s: serving %v, %v: an unreadable project must refuse", id, serving, err)
		}
	}
	if _, err := apppreviews.NewProjectStanding(guard, f.instances, nil).Serving(context.Background(), standingContainer); err == nil {
		t.Error("a missing container store served a container project")
	}
}

func TestProjectStanding_RefusesAProjectWhoseCreatorIsSuspendedAndOneWhoseBackupsArePending(t *testing.T) {
	f := newStandingFixture(t)
	guard := orgguard.New(f.instances, func(context.Context) (map[string]bool, error) { return nil, nil }).
		WithSuspendedUsers(func(context.Context) (map[string]bool, error) { return map[string]bool{"u1": true}, nil }).WithContainers(f.projects)
	if serving, err := apppreviews.NewProjectStanding(guard, f.instances, f.projects).Serving(context.Background(), standingDatabase); err != nil || serving {
		t.Errorf("a suspended creator: serving %v, %v", serving, err)
	}
	g := newStandingFixture(t)
	g.instances.Items[standingDatabase].Status = string(domain.StatusBackupsPendingDelete)
	if serving, err := g.standing().Serving(context.Background(), standingDatabase); err != nil || serving {
		t.Errorf("backups pending delete: serving %v, %v", serving, err)
	}
	err := g.projects.WithV2Writer(context.Background(), func(w storage.ProjectWriter) error {
		return w.UpdateProject(context.Background(), &domain.Project{ID: standingContainer, OrgID: "o1", OwnerID: "u1", Status: domain.ProjectBackupsPendingDelete})
	})
	if err != nil {
		t.Fatal(err)
	}
	if serving, err := g.standing().Serving(context.Background(), standingContainer); err != nil || serving {
		t.Errorf("container with backups pending delete: serving %v, %v", serving, err)
	}
}
