package service

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/storagebudget"
)

func TestCreateReadReplica_RefusesWhenPlatformStorageWouldBeExceeded(t *testing.T) {
	create := func(t *testing.T, capacity int64) (error, *fakeReplicaBuilder, *ProvisioningService, string) {
		t.Helper()
		builder := &fakeReplicaBuilder{}
		svc, source := replicaSetup(t, builder, func(s *domain.DatabaseInstance) { s.StorageSize = "50Gi" })
		kube := svc.k8sClient.(*k8s.MockClient)
		svc.SetStorageBudget(storagebudget.New(storagebudget.NewClusterSource(storagebudget.FixedCapacity(capacity), kube), 80))
		_, err := svc.CreateReadReplica(context.Background(), source, ReplicaRequest{Name: "r"})
		return err, builder, svc, source
	}
	err, builder, svc, source := create(t, 10<<30)
	if !errors.Is(err, storagebudget.ErrExceeded) {
		t.Fatalf("a 50Gi replica into 10Gi of storage: %v, want the storage budget refusal", err)
	}
	if replicas, _ := svc.ListReadReplicas(source); len(replicas) != 0 || len(builder.built) != 0 {
		t.Fatalf("a refused replica left %d rows and %d builds", len(replicas), len(builder.built))
	}
	// Control: the same replica with room for it is made.
	if err, _, _, _ := create(t, 1<<40); err != nil {
		t.Fatalf("the same replica with room: %v", err)
	}
}

func TestCreateReadReplica_RefusalNamesReplicaHeldByDeletionGrace(t *testing.T) {
	svc, source := replicaSetup(t, &fakeReplicaBuilder{})
	replica, err := svc.CreateReadReplica(context.Background(), source, ReplicaRequest{Name: "orders"})
	if err != nil {
		t.Fatal(err)
	}
	_, err = svc.CreateReadReplica(context.Background(), source, ReplicaRequest{Name: "two"})
	if !errors.Is(err, ErrReplicaLimitReached) || !strings.Contains(err.Error(), `"orders" (being created)`) {
		t.Fatalf("a replica being built holds the slot, and the refusal says so: %v", err)
	}

	stored, _ := svc.store.FindByProjectID(replica.ProjectID)
	due := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)
	stored.Status, stored.DeletionDueAt = string(domain.StatusPendingDeletion), &due
	if err := svc.store.Update(stored); err != nil {
		t.Fatal(err)
	}
	_, err = svc.CreateReadReplica(context.Background(), source, ReplicaRequest{Name: "two"})
	want := `"orders" is waiting for deletion and holds a slot until 2026-12-29`
	if !errors.Is(err, ErrReplicaLimitReached) || !strings.Contains(err.Error(), want) {
		t.Fatalf("got %v, want it to contain %q", err, want)
	}
	for _, leak := range []string{replica.ProjectID, "org1", "PENDING_DELETION"} {
		if strings.Contains(err.Error(), leak) {
			t.Errorf("the refusal shows %q: %v", leak, err)
		}
	}
}

// A replica that failed before it was ready frees its slot, as a failed project does (EXC-1096); one that is
// still waiting for deletion keeps it (see the test above).
func TestCreateReadReplica_AFailedReplicaFreesItsSlot(t *testing.T) {
	svc, source := replicaSetup(t, &fakeReplicaBuilder{})
	first, err := svc.CreateReadReplica(context.Background(), source, ReplicaRequest{Name: "one"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.CreateReadReplica(context.Background(), source, ReplicaRequest{Name: "two"}); !errors.Is(err, ErrReplicaLimitReached) {
		t.Fatalf("control: a replica being built holds the slot: %v", err)
	}
	stored, _ := svc.store.FindByProjectID(first.ProjectID)
	stored.Status = string(domain.StageFailed)
	if err := svc.store.Update(stored); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.CreateReadReplica(context.Background(), source, ReplicaRequest{Name: "two"}); err != nil {
		t.Fatalf("a failed replica must free its slot: %v", err)
	}
}
