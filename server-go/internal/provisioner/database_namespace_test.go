package provisioner

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// EXC-946: a database added to a project container is built in a namespace of its own, fenced to the
// container's apps.

const testContainerID = "prj-aaaaaaaaaaaa"

func containerDatabaseRequest() domain.ProvisioningRequest {
	return domain.ProvisioningRequest{
		ProjectName: "dbtwo", OrgID: "org1", DBType: domain.PostgreSQL, PostgresVersion: "17",
		ContainerID: testContainerID,
	}
}

func TestContainerDatabaseIsBuiltInAFencedNamespaceOfItsOwn(t *testing.T) {
	mock := documentDBKube()
	pc := NewProvisionContext(nil, nil)

	result, err := NewPostgreSQLProvisioner(mock, "").ProvisionWithRollback(context.Background(),
		containerDatabaseRequest(), config.TierConfig{Instances: 1, StorageSize: "5Gi"}, pc)
	if err != nil {
		t.Fatalf("provision: %v", err)
	}
	if !slices.Contains(mock.Calls, "CreateDatabaseNamespace:org1-dbtwo/"+testContainerID) {
		t.Fatalf("the namespace was not made as a database namespace of the container: %v", mock.Calls)
	}
	if calledWithPrefix(mock, "CreateProjectNamespace:") {
		t.Fatal("the namespace was made without the container fence")
	}
	if result.Namespace != "org1-dbtwo" || mock.NamespaceLabels["org1-dbtwo"][k8s.ContainerLabelKey] != testContainerID {
		t.Fatalf("namespace %q labels %v", result.Namespace, mock.NamespaceLabels["org1-dbtwo"])
	}

	pc.Rollback(context.Background())
	if !slices.Contains(mock.Calls, "DeleteNamespace:org1-dbtwo") {
		t.Fatal("a failed build left the database's own namespace behind")
	}
}

func TestMySQLContainerDatabaseNamespaceIsFencedToo(t *testing.T) {
	mock := k8s.NewMockClient()
	pc := NewProvisionContext(nil, nil)
	req := containerDatabaseRequest()

	if err := NewMySQLProvisioner(mock).ensureNamespace(context.Background(), req, "org1-dbtwo", pc); err != nil {
		t.Fatalf("ensure namespace: %v", err)
	}
	if !slices.Contains(mock.Calls, "CreateDatabaseNamespace:org1-dbtwo/"+testContainerID) || calledWithPrefix(mock, "CreateProjectNamespace:") {
		t.Fatalf("calls %v, want a database namespace of the container", mock.Calls)
	}
}

func TestContainerDatabaseNamespaceRefusesAnIdThatIsNotAContainer(t *testing.T) {
	for _, id := range []string{"proj-abc", "org1", "prj-"} {
		mock := k8s.NewMockClient()
		req := containerDatabaseRequest()
		req.ContainerID = id
		err := ensureBuildNamespace(context.Background(), mock, nil, req, "org1-dbtwo", NewProvisionContext(nil, nil))
		if !errors.Is(err, k8s.ErrContainerRequired) {
			t.Errorf("container %q: got %v, want ErrContainerRequired", id, err)
		}
		if len(mock.Namespaces) != 0 {
			t.Errorf("container %q: a namespace was made: %v", id, mock.Namespaces)
		}
	}
}

func TestContainerDatabaseNeverGoesIntoAnExistingNamespace(t *testing.T) {
	mock := k8s.NewMockClient()
	mock.Namespaces["org1-apps"] = true
	req := containerDatabaseRequest()
	req.IntoExistingNamespace = true

	err := ensureBuildNamespace(context.Background(), mock, nil, req, "org1-apps", NewProvisionContext(nil, nil))
	if !errors.Is(err, errNamespaceChoiceConflict) {
		t.Fatalf("got %v, want the two namespace choices refused together", err)
	}
}

func TestTheUnrolledBuildFencesAContainerDatabaseNamespaceToo(t *testing.T) {
	mock := documentDBKube()
	req := containerDatabaseRequest()

	if err := NewPostgreSQLProvisioner(mock, "").provisionNamespace(context.Background(), req, "dbtwo", "org1-dbtwo"); err != nil {
		t.Fatalf("provision namespace: %v", err)
	}
	if !slices.Contains(mock.Calls, "CreateDatabaseNamespace:org1-dbtwo/"+testContainerID) || calledWithPrefix(mock, "CreateProjectNamespace:") {
		t.Fatalf("calls %v, want a database namespace of the container", mock.Calls)
	}
}
