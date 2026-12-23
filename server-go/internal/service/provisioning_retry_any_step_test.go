package service

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// EXC-1203: "try again" works after a create fails at any step, also the namespace step and the last write.

var errCut = errors.New("connection cut")

// cutNamespaceCreate makes the namespace and loses the answer, or does not make it.
type cutNamespaceCreate struct {
	k8s.KubeClient
	cut   bool
	lands bool
	// unreachable also loses the rollback's removal.
	unreachable bool
}

func (c *cutNamespaceCreate) CreateProjectNamespace(ctx context.Context, name, orgID string) error {
	if !c.cut {
		return c.KubeClient.CreateProjectNamespace(ctx, name, orgID)
	}
	if c.lands {
		if err := c.KubeClient.CreateProjectNamespace(ctx, name, orgID); err != nil {
			return err
		}
	}
	return errCut
}

// refusedActivation refuses the write that would record the project ACTIVE.
type refusedActivation struct {
	*storage.FileSystemStore
	lost bool
}

func (l *refusedActivation) UpdateIfStatus(inst *domain.DatabaseInstance, expected string) error {
	if l.lost && inst.Status == rowActive {
		return errCut
	}
	return l.FileSystemStore.UpdateIfStatus(inst, expected)
}

func retryReady(t *testing.T, svc *ProvisioningService) {
	t.Helper()
	ledger := fakestore.NewRetryLedger()
	svc.SetFailedRetry(ledger, ledger)
	deleter := newFakeObjectDeleter()
	svc.SetBackupPurger(newTestPurger(deleter))
	svc.SetBackupCredentials(newTestIssuer(t, &recordingMinter{}, deleter))
}

func withCluster(svc *ProvisioningService, cluster k8s.KubeClient) {
	svc.k8sClient = cluster
	svc.factory = provisioner.NewFactory(provisioner.NewPostgreSQLProvisioner(cluster, ""))
}

func (c *cutNamespaceCreate) DeleteNamespace(ctx context.Context, name string) error {
	if c.cut && c.unreachable {
		return errCut
	}
	return c.KubeClient.DeleteNamespace(ctx, name)
}

func createToFail(t *testing.T, svc *ProvisioningService) *domain.ProvisioningResponse {
	t.Helper()
	resp, err := svc.Provision(context.Background(), domain.ProvisioningRequest{
		ProjectName: "stuck-db", OrgID: "org1", OwnerID: testUser1, DBType: domain.PostgreSQL, PostgresVersion: "17",
	})
	if err != nil || resp.Status != rowFailed {
		t.Fatalf("the create should have failed: %+v %v", resp, err)
	}
	return resp
}

func assertRetryBuilds(t *testing.T, svc *ProvisioningService, projectID string) {
	t.Helper()
	resp, err := svc.RetryFailedProject(context.Background(), projectID, retryActor, "")
	if err != nil {
		t.Fatalf("try again: %v", err)
	}
	if resp.Status != rowActive || resp.NoDatabase {
		t.Fatalf("try again did not build the database: %+v", resp)
	}
}

func TestACreateCutAtTheNamespaceStepCanBeTriedAgain(t *testing.T) {
	for name, lands := range map[string]bool{"the namespace was not made": false, "the namespace was made": true} {
		t.Run(name, func(t *testing.T) {
			svc, _, mock := setupProvisioningTest(t)
			retryReady(t, svc)
			cut := &cutNamespaceCreate{KubeClient: mock, cut: true, lands: lands}
			withCluster(svc, cut)
			resp := createToFail(t, svc)
			cut.cut = false
			if mock.Namespaces["org1-"+resp.ProjectID] {
				t.Fatal("the failed create left its namespace")
			}
			assertRetryBuilds(t, svc, resp.ProjectID)
		})
	}
}

func TestACreateWithTheClusterUnreachableCanBeTriedAgainOnceItAnswers(t *testing.T) {
	svc, _, mock := setupProvisioningTest(t)
	retryReady(t, svc)
	cut := &cutNamespaceCreate{KubeClient: mock, cut: true, unreachable: true}
	withCluster(svc, cut)
	resp := createToFail(t, svc)
	cut.cut = false

	svc.RetryFailedRollbacks(context.Background())

	assertRetryBuilds(t, svc, resp.ProjectID)
}

// A namespace somebody else holds under the name is never removed by the rollback.
func TestACreateThatFindsItsNamespaceTakenRemovesNothing(t *testing.T) {
	svc, _, mock := setupProvisioningTest(t)
	mock.NamespaceError = apierrors.NewAlreadyExists(schema.GroupResource{Resource: "namespaces"}, "taken")

	createToFail(t, svc)

	for _, call := range mock.Calls {
		if strings.HasPrefix(call, "DeleteNamespace:") {
			t.Fatalf("removed a namespace the create did not make: %s", call)
		}
	}
}

func TestACreateWhoseLastWriteFailsCanBeTriedAgain(t *testing.T) {
	svc, store, _ := setupProvisioningTest(t)
	retryReady(t, svc)
	lost := &refusedActivation{FileSystemStore: store, lost: true}
	svc.store = lost
	resp := createToFail(t, svc)
	lost.lost = false

	row, err := store.FindByProjectID(resp.ProjectID)
	if err != nil || isProtected(row) {
		t.Fatalf("a failed create must not be protected against deletion: %+v %v", row, err)
	}
	assertRetryBuilds(t, svc, resp.ProjectID)
}
