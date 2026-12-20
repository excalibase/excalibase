package service

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
)

// orgContainersFixture is a service whose containers can be read back after a delete.
func orgContainersFixture(t *testing.T) (*ProvisioningService, linkedContainers, string) {
	t.Helper()
	svc, _, _, empty := containerService(t)
	return svc, svc.containers.(linkedContainers), empty
}

func containerExists(t *testing.T, containers linkedContainers, id string) bool {
	t.Helper()
	_, err := containers.Projects.FindProject(context.Background(), id)
	if err != nil && !errors.Is(err, storage.ErrContainerNotFound) {
		t.Fatal(err)
	}
	return err == nil
}

func removeOrg1(t *testing.T, svc *ProvisioningService, covered map[string]bool) []string {
	t.Helper()
	failed, err := svc.RemoveOrgContainers(context.Background(), "org1", covered)
	if err != nil {
		t.Fatal(err)
	}
	return failed
}

// Every empty container of the org goes, its backups stay for the retention period, and another org keeps its own.
func TestRemoveOrgContainersRemovesTheEmptyOnesAndKeepsTheirBackups(t *testing.T) {
	svc, containers, first := orgContainersFixture(t)
	second, other := newContainer(t, containers, "org1"), newContainer(t, containers, "org2")
	containers.Projects.HoldBackups(second)

	if failed := removeOrg1(t, svc, nil); len(failed) != 0 {
		t.Fatalf("failed = %v", failed)
	}
	if containerExists(t, containers, first) || containerExists(t, containers, second) {
		t.Error("a container of the org is still there")
	}
	if !containerExists(t, containers, other) {
		t.Error("a container of another org was removed")
	}
	if choice, ok := containers.Projects.RetainedChoice(second); !ok || choice != storage.KeepBackups {
		t.Errorf("backups choice = %v (%v), want them kept", choice, ok)
	}
}

// A container that still holds a database stays and is reported, unless the caller already knows that database failed.
func TestRemoveOrgContainersReportsAContainerThatStillHoldsADatabase(t *testing.T) {
	svc, containers, full := orgContainersFixture(t)
	database := addToContainer(t, svc, full).ProjectID
	empty := newContainer(t, containers, "org1")

	for name, tc := range map[string]struct {
		covered map[string]bool
		want    []string
	}{
		"nothing known":          {nil, []string{full}},
		"another database known": {map[string]bool{"proj-other": true}, []string{full}},
		"this database known":    {map[string]bool{database: true}, nil},
	} {
		if failed := removeOrg1(t, svc, tc.covered); !slices.Equal(failed, tc.want) {
			t.Errorf("%s: failed = %v, want %v", name, failed, tc.want)
		}
		if !containerExists(t, containers, full) {
			t.Fatalf("%s: a container with a database was removed", name)
		}
	}
	if containerExists(t, containers, empty) {
		t.Error("the empty container beside it was not removed")
	}
}

func TestRemoveOrgContainersWithoutAContainerStoreDoesNothing(t *testing.T) {
	svc, _, _ := setupProvisioningTest(t)
	svc.containers = nil
	if failed := removeOrg1(t, svc, nil); failed != nil {
		t.Errorf("failed = %v", failed)
	}
}

// failingOrgContainers breaks one read, or removes the container just before our own delete, as another run would.
type failingOrgContainers struct {
	linkedContainers
	listErr, servicesErr error
	takenFirst           bool
}

func (f failingOrgContainers) ProjectsOfOrg(ctx context.Context, orgID string) ([]domain.Project, error) {
	if f.listErr != nil {
		return nil, f.listErr
	}
	return f.linkedContainers.ProjectsOfOrg(ctx, orgID)
}

func (f failingOrgContainers) ServicesOfProject(ctx context.Context, id string) ([]domain.ProjectService, error) {
	if f.servicesErr != nil {
		return nil, f.servicesErr
	}
	return f.linkedContainers.ServicesOfProject(ctx, id)
}

func (f failingOrgContainers) WithV2Writer(ctx context.Context, fn func(storage.ProjectWriter) error) error {
	if f.takenFirst {
		return fakestore.NewProjects().WithV2Writer(ctx, fn)
	}
	return f.linkedContainers.WithV2Writer(ctx, fn)
}

func TestRemoveOrgContainersAnswersAnUnreadableList(t *testing.T) {
	svc, containers, _ := orgContainersFixture(t)
	down := errors.New("database down")
	svc.SetContainerStore(failingOrgContainers{linkedContainers: containers, listErr: down})
	if _, err := svc.RemoveOrgContainers(context.Background(), "org1", nil); !errors.Is(err, down) {
		t.Fatalf("err = %v", err)
	}
}

// When what the container holds cannot be read, the failure is reported rather than taken as known.
func TestRemoveOrgContainersReportsWhenTheServicesCannotBeRead(t *testing.T) {
	svc, containers, full := orgContainersFixture(t)
	database := addToContainer(t, svc, full).ProjectID
	svc.SetContainerStore(failingOrgContainers{linkedContainers: containers, servicesErr: errors.New("database down")})
	if failed := removeOrg1(t, svc, map[string]bool{database: true}); !slices.Equal(failed, []string{full}) {
		t.Errorf("failed = %v, want %s", failed, full)
	}
}

func TestRemoveOrgContainersCountsAContainerAnotherRunRemovedAsDone(t *testing.T) {
	svc, containers, _ := orgContainersFixture(t)
	svc.SetContainerStore(failingOrgContainers{linkedContainers: containers, takenFirst: true})
	if failed := removeOrg1(t, svc, nil); len(failed) != 0 {
		t.Errorf("failed = %v", failed)
	}
}
