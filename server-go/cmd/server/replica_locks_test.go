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

// lifecyclePool is a store that has the lifecycle lock pool, as the Postgres one does.
type lifecyclePool struct{ source *locktest.Source }

func (p lifecyclePool) LifecycleLock(key int64) storage.LeaderLock { return p.source.Lock(key) }

type onlyBudgetSource struct{}

func (onlyBudgetSource) Capacity(context.Context) (int64, error) { return 100 << 30, nil }
func (onlyBudgetSource) StorageAllocated(context.Context) (k8s.StorageAllocation, error) {
	return k8s.StorageAllocation{}, nil
}

// EXC-914: the budget and the function secrets take the platform database's
// lock, so a second replica waits for them. Inside each, the lock is held.
func TestReplicaLocksAreTakenFromTheLifecyclePool(t *testing.T) {
	pool := lifecyclePool{source: locktest.NewSource()}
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

func TestHostMySQLRunsTakeTheLifecyclePool(t *testing.T) {
	shareHostMySQLRunLock(nil, lifecyclePool{source: locktest.NewSource()})
	adapter := hostMySQLBackupAdapter(provisioner.NewDockerMySQLProvisioner(nil), nil, nil, nil, nil, "b", nil)
	shareHostMySQLRunLock(adapter, struct{}{})
	shareHostMySQLRunLock(adapter, lifecyclePool{source: locktest.NewSource()})
}

func TestMCPConfirmationsLiveInTheStoreThatHasTheTable(t *testing.T) {
	if mcpConfirmStoreOf(struct{}{}) != nil || mcpConfirmStoreOf(nil) != nil {
		t.Error("a store without the table was given a confirmation store")
	}
	if mcpConfirmStoreOf(&pgstore.Store{}) == nil {
		t.Error("the Postgres store's confirmation table is not used")
	}
}
