package main

import (
	"context"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/edgefn"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/storage"
	pgstore "github.com/excalibase/provisioning-poc/internal/storage/postgres"
	"github.com/excalibase/provisioning-poc/internal/storagebudget"
	"github.com/excalibase/provisioning-poc/internal/testutil/locktest"
)

// innerPool is a store that has the inner lock pool, as the Postgres one does.
type innerPool struct{ source *locktest.Source }

func (p innerPool) InnerLock(key int64) storage.LeaderLock { return p.source.Lock(key) }

// leaseOnlyPool has the lifecycle pool and not the inner one: locks taken inside
// an operation must not come from it, or they compete with the leases.
type leaseOnlyPool struct{ source *locktest.Source }

func (p leaseOnlyPool) LifecycleLock(key int64) storage.LeaderLock { return p.source.Lock(key) }

type onlyBudgetSource struct{}

func (onlyBudgetSource) Capacity(context.Context) (int64, error) { return 100 << 30, nil }
func (onlyBudgetSource) StorageAllocated(context.Context) (k8s.StorageAllocation, error) {
	return k8s.StorageAllocation{}, nil
}

// EXC-914: the budget and the function secrets take the platform database's
// lock, so a second replica waits for them. Inside each, the lock is held.
func TestReplicaLocksAreTakenFromTheLifecyclePool(t *testing.T) {
	pool := innerPool{source: locktest.NewSource()}
	budget := storagebudget.New(onlyBudgetSource{}, 80)
	shareReplicaLocks(pool, budget)
	t.Cleanup(func() { edgefn.ShareSecretsLock(nil) })

	err := budget.Reserve(context.Background(), 1<<30, "a disk", func() error {
		if pool.source.Holders() != 1 {
			t.Errorf("the budget held %d locks inside a reserve, want 1", pool.source.Holders())
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	unlock, err := edgefn.LockProjectSecrets(context.Background(), "p1")
	if err != nil {
		t.Fatal(err)
	}
	if pool.source.Holders() != 1 {
		t.Errorf("the secrets lock held %d locks, want 1", pool.source.Holders())
	}
	unlock()
	if pool.source.Holders() != 0 {
		t.Errorf("%d locks left held", pool.source.Holders())
	}
}

func TestAStoreWithoutALifecyclePoolKeepsTheInProcessLocks(t *testing.T) {
	budget := storagebudget.New(onlyBudgetSource{}, 80)
	shareReplicaLocks(struct{}{}, budget)
	shareReplicaLocks(nil, nil)
	unlock, err := edgefn.LockProjectSecrets(context.Background(), "p1")
	if err != nil {
		t.Fatal(err)
	}
	unlock()
}

func TestHostMySQLRunsTakeTheInnerPool(t *testing.T) {
	adapter := hostMySQLBackupAdapter(provisioner.NewDockerMySQLProvisioner(nil), nil, nil, nil, nil, "b", nil)
	if adapter.RunLockShared() {
		t.Fatal("a fresh adapter shares its run lock")
	}
	shareHostMySQLRunLock(adapter, struct{}{})
	if adapter.RunLockShared() {
		t.Error("a store with no lock pool shared the run lock")
	}
	shareHostMySQLRunLock(adapter, leaseOnlyPool{source: locktest.NewSource()})
	if adapter.RunLockShared() {
		t.Error("the run lock was taken from the lifecycle pool, where it would starve the leases")
	}
	shareHostMySQLRunLock(nil, innerPool{source: locktest.NewSource()})
	shareHostMySQLRunLock(adapter, innerPool{source: locktest.NewSource()})
	if !adapter.RunLockShared() {
		t.Error("the run lock is not shared though the store has an inner pool")
	}
}

func TestReplicaLocksNeverComeFromTheLifecyclePool(t *testing.T) {
	leases := leaseOnlyPool{source: locktest.NewSource()}
	budget := storagebudget.New(onlyBudgetSource{}, 80)
	shareReplicaLocks(leases, budget)
	t.Cleanup(func() { edgefn.ShareSecretsLock(nil) })
	if err := budget.Reserve(context.Background(), 1<<30, "a disk", func() error {
		if leases.source.Holders() != 0 {
			t.Error("the budget lock was taken from the lifecycle pool")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestMCPConfirmationsLiveInTheStoreThatHasTheTable(t *testing.T) {
	if mcpConfirmStoreOf(struct{}{}) != nil || mcpConfirmStoreOf(nil) != nil {
		t.Error("a store without the table was given a confirmation store")
	}
	if mcpConfirmStoreOf(&pgstore.Store{}) == nil {
		t.Error("the Postgres store's confirmation table is not used")
	}
}

// EXC-916 review: one replica's in-process claim is the whole claim, so an
// import there takes no lock from the shared lifecycle pool.
func TestTheImportLockIsSharedFromTwoReplicasUp(t *testing.T) {
	pool := leaseOnlyPool{source: locktest.NewSource()}
	if importLockOf(1, pool) != nil {
		t.Error("one replica takes a shared import lock")
	}
	if importLockOf(2, pool) == nil {
		t.Error("two replicas take no shared import lock")
	}
}
