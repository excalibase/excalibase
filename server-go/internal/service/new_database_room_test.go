package service

import (
	"context"
	"errors"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// clusterWriteMarks records whether each database cluster was written as a new database's.
type clusterWriteMarks struct {
	*k8s.MockClient
	marks []bool
}

func (c *clusterWriteMarks) ApplyCRD(ctx context.Context, gvr schema.GroupVersionResource, namespace string, obj *unstructured.Unstructured) error {
	if gvr == k8s.CNPGClusterGVR {
		c.marks = append(c.marks, k8s.IsForNewDatabase(ctx))
	}
	return c.MockClient.ApplyCRD(ctx, gvr, namespace, obj)
}

// The second room check asks only a new database, so creating one has to say it is.
func TestACreateWritesItsClusterAsANewDatabase(t *testing.T) {
	svc, _, mock := setupProvisioningTest(t)
	writes := &clusterWriteMarks{MockClient: mock}
	svc.factory = provisioner.NewFactory(provisioner.NewPostgreSQLProvisioner(writes, ""))

	if _, err := svc.Provision(context.Background(), domain.ProvisioningRequest{ProjectName: "p", OrgID: "org1", DBType: domain.PostgreSQL, PostgresVersion: "17"}); err != nil {
		t.Fatalf("Provision: %v", err)
	}

	if len(writes.marks) != 1 || !writes.marks[0] {
		t.Fatalf("cluster writes = %v, want one marked as a new database", writes.marks)
	}
}

func TestARefusalAtTheClusterWriteReadsAsNoRoomForTheDatabase(t *testing.T) {
	if got := ownRefusal(errors.Join(errors.New("apply cluster"), k8s.ErrNoVolumeRoom)); got != domain.MsgNoRoomForDatabase {
		t.Fatalf("the customer reads %q", got)
	}
}

// A database being restored has no cluster for a while and keeps its room: only one still being created
// is left out of the count made for another create.
func TestOnlyADatabaseBeingCreatedIsMarkedAsBuilding(t *testing.T) {
	svc, _, _ := setupProvisioningTest(t)
	instances := []*domain.DatabaseInstance{}
	for _, status := range []string{string(domain.StatusProvisioning), string(domain.StatusRestoring), string(domain.StatusActive)} {
		instances = append(instances, &domain.DatabaseInstance{ProjectID: status, Status: status, Namespace: "org1-x",
			Infra: domain.NewInfraNames("x"), StorageSize: "1Gi", Tier: domain.Free})
	}

	disks := askedDisksOf(svc, instances)

	if len(disks) != 3 || !disks[0].Building || disks[1].Building || disks[2].Building {
		t.Fatalf("disks = %+v, want only the first building", disks)
	}
}
