package service

import (
	"context"
	"errors"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// A restore creates a cluster, so it is refused for want of room as a new
// project is, not left waiting for pods that cannot be scheduled.
func TestRestorePlanRefusesWhenTheClusterHasNoRoom(t *testing.T) {
	full := map[string]k8s.ClusterCapacity{
		"cpu":    {AllocatableCPUMilli: 8000, RequestedCPUMilli: 7990, AllocatableMemBytes: 64 << 30},
		"memory": {AllocatableCPUMilli: 8000, AllocatableMemBytes: 64 << 30, RequestedMemBytes: 64<<30 - 1<<20},
	}
	for name, capacity := range full {
		t.Run(name, func(t *testing.T) {
			svc, _, kube := setupProvisioningTest(t)
			withPlatformBackupKey(t, svc)
			setOrgTier(svc, "org1", domain.Standard)
			kube.Capacity = capacity
			kube.CRDs["/src-postgres"] = &unstructured.Unstructured{Object: map[string]any{"metadata": map[string]any{"name": "src-postgres"}}}

			_, err := svc.RestorePlan(context.Background(), &domain.DatabaseInstance{
				ProjectID: "src", OrgID: "org1", StorageSize: "50Gi", Infra: domain.NewInfraNames("src")})

			if !errors.Is(err, errNotEnoughCapacity) {
				t.Fatalf("err: got %v, want errNotEnoughCapacity", err)
			}
			if got := publicRestoreFailure(err); got != errNotEnoughCapacity.Error() {
				t.Errorf("the user reads %q", got)
			}
		})
	}
}

// A single host has no cluster to ask, so nothing there refuses the restore.
func TestRestoreRoomIsNotAskedForWithoutACluster(t *testing.T) {
	svc := NewProvisioningService(nil, nil, nil)

	err := svc.requireRestoreRoom(context.Background(), sourceInstance(), domain.Standard,
		config.TierConfig{Instances: 1, CPU: "1", Memory: "1Gi"})

	if err != nil {
		t.Fatalf("requireRestoreRoom: %v", err)
	}
}

// Copies that cannot each have a node refuse the restore before room is asked.
func TestRestoreRoomRefusesCopiesWithNoNodesToHoldThem(t *testing.T) {
	svc, _, kube := setupProvisioningTest(t)
	kube.Capacity = k8s.ClusterCapacity{Nodes: []k8s.NodeCapacity{{Name: "n1"}}}

	err := svc.requireRestoreRoom(context.Background(), sourceInstance(), domain.Standard,
		config.TierConfig{Instances: 3, CPU: "1", Memory: "1Gi"})

	var short *NotEnoughNodesError
	if !errors.As(err, &short) {
		t.Fatalf("three copies on one node: got %v", err)
	}
}
