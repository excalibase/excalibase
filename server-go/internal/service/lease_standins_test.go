package service

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// standInPool stands in for a lease pool: a number of connections, and a short wait for one.
type standInPool struct {
	conns chan struct{}
	wait  time.Duration
	mu    sync.Mutex
	held  map[int64]bool
}

func newStandInPool(size int) *standInPool {
	return &standInPool{conns: make(chan struct{}, size), wait: 2 * time.Second, held: map[int64]bool{}}
}

type standInLock struct {
	p   *standInPool
	key int64
}

func (p *standInPool) lock(key int64) storage.LeaderLock { return &standInLock{p, key} }

func (l *standInLock) Acquire(ctx context.Context) (storage.LeaderLease, bool, error) {
	ctx, cancel := context.WithTimeout(ctx, l.p.wait)
	defer cancel()
	select {
	case l.p.conns <- struct{}{}:
	case <-ctx.Done():
		return nil, false, fmt.Errorf("%w: acquire conn", storage.ErrPoolBusy)
	}
	l.p.mu.Lock()
	defer l.p.mu.Unlock()
	if l.p.held[l.key] {
		<-l.p.conns
		return nil, false, nil
	}
	l.p.held[l.key] = true
	return l, true, nil
}

func (l *standInLock) Release(context.Context) error {
	l.p.mu.Lock()
	defer l.p.mu.Unlock()
	if l.p.held[l.key] {
		delete(l.p.held, l.key)
		<-l.p.conns
	}
	return nil
}

func (l *standInLock) Valid(context.Context) bool { return true }

// slowPauser keeps which databases are up. A project in hang stands still until its channel closes.
type slowPauser struct {
	mu     sync.Mutex
	up     map[string]bool
	hang   map[string]chan struct{}
	starts int
	before func(id string)
}

func (p *slowPauser) step(id string, up bool) error {
	if h := p.hang[id]; h != nil {
		<-h
	}
	if p.before != nil {
		p.before(id)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.up[id] = up
	if up {
		p.starts++
	}
	return nil
}

func (p *slowPauser) WorkloadStopped(_ context.Context, _, id string) (bool, error) {
	return !p.isUp(id), nil
}
func (p *slowPauser) isUp(id string) bool                                   { p.mu.Lock(); defer p.mu.Unlock(); return p.up[id] }
func (p *slowPauser) StopReplication(context.Context, string, string) error { return nil }
func (p *slowPauser) Pause(_ context.Context, _, id string) error           { return p.step(id, false) }
func (p *slowPauser) Resume(_ context.Context, _, id string) error          { return p.step(id, true) }

// stuckBackups is a last backup that stands still for the projects in hang.
type stuckBackups struct{ hang map[string]chan struct{} }

func (b stuckBackups) BackupsConfigured(string) (bool, error) { return true, nil }
func (b stuckBackups) TriggerManualBackup(_ context.Context, id string) (map[string]interface{}, error) {
	if h := b.hang[id]; h != nil {
		<-h
	}
	return map[string]interface{}{"id": "bk-" + id}, nil
}
func (b stuckBackups) LatestBackupID(_ context.Context, id string) (string, error) {
	return "bk-" + id, nil
}
func (b stuckBackups) BackupStatus(context.Context, string, string) (string, error) {
	return "COMPLETED", nil
}

func pauseBesideService(t *testing.T, claims ProjectOperationClaimer, p *slowPauser, backups PrePauseBackup) (*PauseService, storage.InstanceStore) {
	t.Helper()
	store, err := storage.NewFileSystemStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if p.up == nil {
		p.up = map[string]bool{}
	}
	return NewPauseService(PauseServiceConfig{Instances: store, Claimer: claims, Backups: backups,
		Pausers:       map[domain.DeploymentMode]provisioner.Pauser{domain.ModeK8s: p, domain.ModeDocker: p},
		EnginePausers: map[domain.DatabaseType]provisioner.Pauser{domain.MySQL: p},
		Poller:        provisioner.NewPoller(20*time.Millisecond, 5*time.Second)}), store
}

func addProject(t *testing.T, store storage.InstanceStore, kind, id, org, status string) {
	t.Helper()
	inst := &domain.DatabaseInstance{ProjectID: id, OrgID: org, Status: status, DeploymentMode: domain.ModeK8s,
		Namespace: "ns-" + id, Tier: domain.Free, DBType: domain.PostgreSQL}
	if kind == "mysql" {
		inst.DBType = domain.MySQL
	}
	inst.DocumentDB = kind == "documentdb"
	if err := store.Create(inst); err != nil {
		t.Fatal(err)
	}
}

func projectState(store storage.InstanceStore, id string) string {
	i, err := store.FindByProjectID(id)
	if err != nil || i == nil {
		return "unreadable"
	}
	return i.Status
}

func finishesWithin(d time.Duration, f func() error) (error, bool) {
	done := make(chan error, 1)
	go func() { done <- f() }()
	select {
	case err := <-done:
		return err, true
	case <-time.After(d):
		return nil, false
	}
}

func shortPoolWait(t *testing.T, d time.Duration) {
	t.Helper()
	was := storage.PoolWait
	storage.PoolWait = d
	t.Cleanup(func() { storage.PoolWait = was })
}

// longRuns starts n pauses that never end; the cleanup ends them and waits.
func longRuns(t *testing.T, p *slowPauser, store storage.InstanceStore, svc *PauseService, n int, org func(int) string) {
	t.Helper()
	end := make(chan struct{})
	var runs sync.WaitGroup
	for i := range n {
		p.hang[fmt.Sprintf("a%d", i)] = end
	}
	for i := range n {
		id := fmt.Sprintf("a%d", i)
		addProject(t, store, "", id, org(i), "ACTIVE")
		runs.Add(1)
		go func() { defer runs.Done(); _ = svc.Pause(context.Background(), id, "manual") }()
	}
	t.Cleanup(func() { close(end); runs.Wait() })
	time.Sleep(200 * time.Millisecond)
}

func ownOrg(i int) string { return fmt.Sprintf("org%d", i) }
func oneOrg(int) string   { return "big" }

func passNow(store storage.InstanceStore, svc *PauseService) *InterruptedWork {
	w := NewInterruptedWork(store, svc, svc, nil)
	w.now = func() time.Time { return time.Now().Add(20 * time.Second) }
	return w
}
