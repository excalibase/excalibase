//go:build integration

package service

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/storage/postgres"
	"github.com/excalibase/provisioning-poc/internal/testutil/pgstore"
)

// roomNodes stands in for the cluster: pod places, pods that appear some time after the order, pods that wait.
type roomNodes struct {
	mu           sync.Mutex
	free         int64
	db           int64 // pods of one database
	appear, give time.Duration
	placed       map[string]int64
	waiting      map[string]int64
}

func newRoomNodes(free int64, appear time.Duration) *roomNodes {
	return &roomNodes{free: free, db: 1, appear: appear, give: 5 * time.Second, placed: map[string]int64{}, waiting: map[string]int64{}}
}

func (n *roomNodes) GetClusterCapacity(context.Context) (k8s.ClusterCapacity, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	in, used := map[string]int64{}, int64(0)
	for ns, c := range n.placed {
		in[ns], used = c, used+c
	}
	return k8s.ClusterCapacity{AllocatablePods: 100, Pods: 100 - n.free + used, PodsIn: in, DatabasePodsIn: in}, nil
}

func (n *roomNodes) place() {
	for ns := range n.waiting {
		for n.waiting[ns] > 0 {
			var used int64
			for _, c := range n.placed {
				used += c
			}
			if used >= n.free {
				return
			}
			n.waiting[ns]--
			n.placed[ns]++
		}
	}
}

func (n *roomNodes) start(ns string, pods int64) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.waiting[ns] += pods
	n.place()
}

func (n *roomNodes) waits(ns string) int64 {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.place()
	return n.waiting[ns]
}

func (n *roomNodes) WorkloadStopped(_ context.Context, ns, _ string) (bool, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.placed[ns]+n.waiting[ns] == 0, nil
}
func (n *roomNodes) StopReplication(context.Context, string, string) error { return nil }
func (n *roomNodes) Pause(context.Context, string, string) error           { return nil }
func (n *roomNodes) Resume(_ context.Context, ns, _ string) error {
	if stopped, _ := n.WorkloadStopped(context.Background(), ns, ""); stopped {
		time.Sleep(n.appear)
		n.start(ns, n.db)
	}
	// As waitForClusterReady: one ready instance is enough.
	for end := time.Now().Add(n.give); n.waits(ns) == n.db; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			return errors.New("the database is not ready in time")
		}
	}
	return nil
}
func (n *roomNodes) RestartReplication(_ context.Context, inst *domain.DatabaseInstance) error {
	n.start(inst.Namespace, 1)
	return nil
}

// slowList is a cluster whose pod list takes time, or never ends.
type slowList struct {
	*roomNodes
	takes time.Duration
}

func (s slowList) GetClusterCapacity(ctx context.Context) (k8s.ClusterCapacity, error) {
	select {
	case <-time.After(s.takes):
		return s.roomNodes.GetClusterCapacity(ctx)
	case <-ctx.Done():
		return k8s.ClusterCapacity{}, ctx.Err()
	}
}

// podRoomLab is two servers' stores on one real platform database.
type podRoomLab struct {
	t        *testing.T
	one, two *postgres.Store
}

func newPodRoomLab(t *testing.T) *podRoomLab {
	t.Helper()
	one, url := pgstore.NewWithURL(t)
	two, err := postgres.New(url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = two.Close() })
	return &podRoomLab{t, one, two}
}

// server is one server; list nil makes a server that counts no places.
func (l *podRoomLab) server(pg *postgres.Store, n *roomNodes, list PodSlotReader) *PauseService {
	s := NewPauseService(PauseServiceConfig{Instances: pg, Claimer: NewAdvisoryOperationClaimer(pg.LifecycleLock), Replication: n,
		Pausers: map[domain.DeploymentMode]provisioner.Pauser{domain.ModeK8s: n}, Poller: provisioner.NewPoller(5*time.Millisecond, time.Second)})
	if list != nil {
		s.SetPodSlots(list, pg.LockProject)
	}
	return s
}

func (l *podRoomLab) add(id, status string, tier domain.TierType) *domain.DatabaseInstance {
	l.t.Helper()
	now := domain.FlexTime{Time: time.Now()}
	row := &domain.DatabaseInstance{ProjectID: id, OrgID: "o" + id, Status: status, DeploymentMode: domain.ModeK8s, Namespace: "ns-" + id,
		Tier: tier, DBType: domain.PostgreSQL, UpdatedAt: &now}
	if err := l.one.Create(row); err != nil {
		l.t.Fatal(err)
	}
	return row
}
