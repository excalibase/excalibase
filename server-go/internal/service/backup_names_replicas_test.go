package service

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/testutil/locktest"
)

// EXC-914: two replicas each remember the stamps they handed out, so a manual
// backup started in the same second on both took one name and the second
// overwrote the first. The name lock and the objects the cluster already holds
// are what they share.
func TestTwoReplicasNameTwoManualK8sBackupsApart(t *testing.T) {
	mock := k8s.NewMockClient()
	locks := locktest.NewSource()
	clock := func() time.Time { return time.Date(2026, 12, 1, 10, 15, 30, 0, time.UTC) }
	first, second := NewK8sBackupAdapter(mock, nil), NewK8sBackupAdapter(mock, nil)
	for _, replica := range []*K8sBackupAdapter{first, second} {
		replica.SetClock(clock)
		replica.SetNameLock(locks.Lock)
	}
	inst := &domain.DatabaseInstance{ProjectID: "proj-a", Namespace: "ns-a"}

	ids := make(chan string, 2)
	var wg sync.WaitGroup
	for _, replica := range []*K8sBackupAdapter{first, second} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ref, err := replica.TriggerManual(context.Background(), inst)
			if err != nil {
				t.Error(err)
				return
			}
			ids <- ref.ID
		}()
	}
	wg.Wait()
	close(ids)
	seen := map[string]bool{}
	for id := range ids {
		seen[id] = true
	}
	if len(seen) != 2 || len(mock.CRDs) != 2 {
		t.Fatalf("names %v, %d backup objects; two replicas must get two of each", seen, len(mock.CRDs))
	}
	if locks.Holders() != 0 {
		t.Errorf("%d name locks left held", locks.Holders())
	}
}

func TestTwoReplicasNameTwoManualMySQLBackupsApart(t *testing.T) {
	lab := newMySQLAdapterLab(t, sourceKeys()...)
	lab.cronJob()
	lab.now = at(11, 58)
	locks := locktest.NewSource()
	lab.adapter.SetNameLock(locks.Lock)
	other := NewMySQLBackupAdapter(MySQLBackupAdapterConfig{
		Kube: lab.mock, MySQL: lab.mysql, Storage: StaticBackupStorage(platformStore()), Records: lab.records,
		OpenStore: func(context.Context, *domain.S3Credentials) (ObjectDeleter, error) { return lab.objects, nil },
	})
	other.SetClock(func() time.Time { return lab.now })
	other.SetNameLock(locks.Lock)

	first, err := lab.adapter.TriggerManual(context.Background(), lab.source)
	if err != nil {
		t.Fatal(err)
	}
	second, err := other.TriggerManual(context.Background(), lab.source)
	if err != nil {
		t.Fatal(err)
	}
	if first.ID == second.ID {
		t.Fatalf("both replicas named their backup %s", first.ID)
	}
}
