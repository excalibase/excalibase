package orgguard_test

import (
	"context"
	"errors"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/orgguard"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
)

const containerID = "prj-aaaaaaaaaaaa"

type failingContainers struct{ storage.ProjectReader }

func (failingContainers) FindProject(context.Context, string) (*domain.Project, error) {
	return nil, errors.New("db down")
}

func containerGuard(t *testing.T, suspendedOrgs map[string]bool, suspendedUsers map[string]bool, containers storage.ProjectReader) *orgguard.Guard {
	t.Helper()
	return orgguard.New(fakestore.NewInstances(), func(context.Context) (map[string]bool, error) { return suspendedOrgs, nil }).
		WithSuspendedUsers(func(context.Context) (map[string]bool, error) { return suspendedUsers, nil }).
		WithServingTTL(0).
		WithContainers(containers)
}

func storedContainer(t *testing.T) *fakestore.Projects {
	t.Helper()
	projects := fakestore.NewProjects()
	err := projects.WithV2Writer(context.Background(), func(w storage.ProjectWriter) error {
		return w.CreateProject(context.Background(), &domain.Project{ID: containerID, OrgID: "o1", OwnerID: "creator", Name: "shop"})
	})
	if err != nil {
		t.Fatal(err)
	}
	return projects
}

func TestContainerOfSuspendedOrgIsRefused(t *testing.T) {
	ctx := context.Background()
	guard := containerGuard(t, map[string]bool{"o1": true}, nil, storedContainer(t))
	if err := guard.CheckServing(ctx, containerID); !errors.Is(err, orgguard.ErrOrgSuspended) {
		t.Errorf("CheckServing on a suspended org's container: %v, want ErrOrgSuspended", err)
	}
	if err := guard.CheckProject(ctx, containerID); !errors.Is(err, orgguard.ErrOrgSuspended) {
		t.Errorf("CheckProject on a suspended org's container: %v, want ErrOrgSuspended", err)
	}
}

func TestContainerOfSuspendedCreatorCannotStartCompute(t *testing.T) {
	ctx := context.Background()
	guard := containerGuard(t, nil, map[string]bool{"creator": true}, storedContainer(t))
	if err := guard.CheckProject(ctx, containerID); !errors.Is(err, orgguard.ErrOrgSuspended) {
		t.Errorf("CheckProject: %v, want ErrOrgSuspended", err)
	}
	if err := guard.CheckServing(ctx, containerID); err != nil {
		t.Errorf("a suspended creator does not take the org's container down: %v", err)
	}
}

func TestHealthyAndUnknownContainersPass(t *testing.T) {
	ctx := context.Background()
	guard := containerGuard(t, map[string]bool{"other": true}, nil, storedContainer(t))
	if err := guard.CheckServing(ctx, containerID); err != nil {
		t.Errorf("healthy container: %v", err)
	}
	if err := guard.CheckServing(ctx, "prj-bbbbbbbbbbbb"); err != nil {
		t.Errorf("unknown container: %v, the caller's own not-found stands", err)
	}
}

func TestUnreadableContainerRefuses(t *testing.T) {
	ctx := context.Background()
	guard := containerGuard(t, nil, nil, failingContainers{})
	if err := guard.CheckServing(ctx, containerID); !errors.Is(err, orgguard.ErrCheckUnavailable) {
		t.Errorf("CheckServing: %v, want ErrCheckUnavailable", err)
	}
	if err := guard.CheckProject(ctx, containerID); !errors.Is(err, orgguard.ErrCheckUnavailable) {
		t.Errorf("CheckProject: %v, want ErrCheckUnavailable", err)
	}
}

func TestContainerIdWithoutContainerStoreIsRefused(t *testing.T) {
	guard := containerGuard(t, map[string]bool{"o1": true}, nil, nil)
	if err := guard.CheckServing(context.Background(), containerID); !errors.Is(err, orgguard.ErrCheckUnavailable) {
		t.Errorf("a prj- id the guard cannot resolve must refuse, got %v", err)
	}
}
