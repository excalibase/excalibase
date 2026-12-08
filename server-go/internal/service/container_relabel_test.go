package service

import (
	"context"
	"errors"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// legacyNamespace makes the container's own namespace as a project made before containers had it: unlabelled.
func legacyNamespace(t *testing.T, svc *ProvisioningService, mock *k8s.MockClient, containerID string) string {
	t.Helper()
	container, err := svc.containers.FindProject(context.Background(), containerID)
	if err != nil {
		t.Fatal(err)
	}
	if err := mock.CreateProjectNamespace(context.Background(), container.Namespace, container.OrgID); err != nil {
		t.Fatal(err)
	}
	return container.Namespace
}

func TestAddedDatabaseLabelsTheProjectsOwnNamespaceSoItsAppsAreAdmitted(t *testing.T) {
	svc, _, mock, container := containerService(t, features.MultiDatabase)
	namespace := legacyNamespace(t, svc, mock, container)

	addToContainer(t, svc, container)
	addToContainer(t, svc, container)

	if got := mock.NamespaceLabels[namespace][k8s.ContainerLabelKey]; got != container {
		t.Errorf("the project's namespace carries container %q, want %s", got, container)
	}
}

func TestAddIsRefusedWhenTheProjectsNamespaceBelongsToAnotherContainer(t *testing.T) {
	svc, store, mock, container := containerService(t, features.MultiDatabase)
	namespace := legacyNamespace(t, svc, mock, container)
	mock.NamespaceLabels[namespace][k8s.ContainerLabelKey] = "prj-bbbbbbbbbbbb"

	_, err := svc.AddContainerDatabase(context.Background(), container, testUser1, addPostgres())

	if !errors.Is(err, k8s.ErrContainerLabelConflict) {
		t.Fatalf("want the add refused on the label conflict, got %v", err)
	}
	if calls := namespaceCalls(mock, "CreateDatabaseNamespace:"); len(calls) != 0 {
		t.Errorf("a database was built for a container whose apps it could not fence: %v", calls)
	}
	if rows, _ := store.FindAll(); len(rows) != 0 {
		t.Errorf("a refused add left rows: %+v", rows)
	}
}

func TestAddWithoutAProjectNamespaceLabelsNothing(t *testing.T) {
	svc, _, mock, container := containerService(t, features.MultiDatabase)

	addToContainer(t, svc, container)

	if len(namespaceCalls(mock, "LabelContainerNamespace:")) != 1 {
		t.Fatalf("the project's namespace must be asked for once, calls %v", mock.Calls)
	}
}
