package backfill

import (
	"context"
	"errors"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// memJobs is a JobStore in memory.
type memJobs struct {
	mu    sync.Mutex
	jobs  map[string]*Job
	next  int
	stale []Job
}

func newMemJobs() *memJobs { return &memJobs{jobs: map[string]*Job{}} }

func (m *memJobs) Create(_ context.Context, job Job) (Job, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, existing := range m.jobs {
		if existing.ProjectID == job.ProjectID && existing.Plan.Statement.Table == job.Plan.Statement.Table && existing.Active() {
			return Job{}, ErrJobActive
		}
	}
	m.next++
	job.ID = strconv.Itoa(m.next)
	m.jobs[job.ID] = &job
	return job, nil
}

func (m *memJobs) Get(_ context.Context, projectID, id string) (Job, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if job, ok := m.jobs[id]; ok && job.ProjectID == projectID {
		return *job, nil
	}
	return Job{}, ErrJobNotFound
}

func (m *memJobs) List(_ context.Context, projectID string) ([]Job, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []Job
	for _, job := range m.jobs {
		if job.ProjectID == projectID {
			out = append(out, *job)
		}
	}
	return out, nil
}

func (m *memJobs) Save(_ context.Context, id string, generation int64, progress Progress) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.jobs[id].Generation != generation {
		return ErrSuperseded
	}
	m.jobs[id].Progress = progress
	return nil
}

func (m *memJobs) RequestStop(ctx context.Context, projectID, id string) error {
	if _, err := m.Get(ctx, projectID, id); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.jobs[id].StopRequested = true
	return nil
}

func (m *memJobs) StopRequested(_ context.Context, id string) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.jobs[id].StopRequested, nil
}

func (m *memJobs) Reopen(ctx context.Context, projectID, id string) (Job, error) {
	job, err := m.Get(ctx, projectID, id)
	if err != nil {
		return Job{}, err
	}
	if job.Progress.Status != StatusStopped && job.Progress.Status != StatusFailed {
		return Job{}, ErrNotResumable
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.jobs[id].StopRequested, m.jobs[id].Progress.Status = false, StatusRunning
	m.jobs[id].Generation++
	return *m.jobs[id], nil
}

func (m *memJobs) RequestStopProject(_ context.Context, projectID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, job := range m.jobs {
		if job.ProjectID == projectID && job.Active() {
			job.StopRequested = true
		}
	}
	return nil
}

func (m *memJobs) ClaimStale(context.Context, time.Duration) ([]Job, error) { return m.stale, nil }

func (m *memJobs) status(id string) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.jobs[id].Progress.Status
}

func jobFor(project, table string) Job {
	return Job{ProjectID: project, Pause: 0,
		Plan: Plan{Key: "id", BatchSize: 10, Statement: Statement{Table: table, Set: "a = 1", Targets: []string{"a"}}}}
}

func waitFor(t *testing.T, what string, condition func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !condition() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func newTestManager(store JobStore, target func(Job) Target, perProject int) *Manager {
	return NewManager(context.Background(), store, target, Options{Sleep: noSleep}, perProject)
}

func TestManagerStartRunsAJobToTheEnd(t *testing.T) {
	store := newMemJobs()
	manager := newTestManager(store, func(Job) Target { return &fakeTarget{max: 25, size: 10} }, 2)
	job, err := manager.Start(context.Background(), jobFor("p1", "orders"))
	if err != nil {
		t.Fatal(err)
	}
	manager.Wait()
	if got := store.status(job.ID); got != StatusDone {
		t.Fatalf("status %s", got)
	}
}

func TestManagerRefusesASecondJobOnTheSameTable(t *testing.T) {
	store := newMemJobs()
	block := make(chan struct{})
	manager := newTestManager(store, func(Job) Target { return &blockingTarget{release: block} }, 5)
	if _, err := manager.Start(context.Background(), jobFor("p1", "orders")); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.Start(context.Background(), jobFor("p1", "orders")); !errors.Is(err, ErrJobActive) {
		t.Fatalf("got %v", err)
	}
	if _, err := manager.Start(context.Background(), jobFor("p2", "orders")); err != nil {
		t.Fatalf("another project may use the same table name: %v", err)
	}
	close(block)
	manager.Wait()
}

func TestManagerCapsJobsPerProject(t *testing.T) {
	store := newMemJobs()
	block := make(chan struct{})
	manager := newTestManager(store, func(Job) Target { return &blockingTarget{release: block} }, 1)
	if _, err := manager.Start(context.Background(), jobFor("p1", "a")); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.Start(context.Background(), jobFor("p1", "b")); !errors.Is(err, ErrTooMany) {
		t.Fatalf("got %v", err)
	}
	close(block)
	manager.Wait()
}

func TestManagerStopAndResume(t *testing.T) {
	store := newMemJobs()
	target := &fakeTarget{max: 1000, size: 10}
	manager := newTestManager(store, func(Job) Target { return target }, 2)
	job, _ := manager.Start(context.Background(), jobFor("p1", "orders"))
	if err := manager.Stop(context.Background(), "p1", job.ID); err != nil {
		t.Fatal(err)
	}
	manager.Wait()
	if got := store.status(job.ID); got != StatusStopped && got != StatusDone {
		t.Fatalf("status %s", got)
	}
	if store.status(job.ID) == StatusStopped {
		if _, err := manager.Resume(context.Background(), "p1", job.ID); err != nil {
			t.Fatal(err)
		}
		manager.Wait()
		if got := store.status(job.ID); got != StatusDone {
			t.Fatalf("after resume %s", got)
		}
	}
}

func TestManagerCannotReachAnotherProjectsJob(t *testing.T) {
	store := newMemJobs()
	manager := newTestManager(store, func(Job) Target { return &fakeTarget{max: 5, size: 10} }, 2)
	job, _ := manager.Start(context.Background(), jobFor("p1", "orders"))
	manager.Wait()
	if err := manager.Stop(context.Background(), "p2", job.ID); !errors.Is(err, ErrJobNotFound) {
		t.Fatalf("stop: %v", err)
	}
	if _, err := manager.Resume(context.Background(), "p2", job.ID); !errors.Is(err, ErrJobNotFound) {
		t.Fatalf("resume: %v", err)
	}
}

func TestManagerStopProjectEndsItsRunsAtOnce(t *testing.T) {
	store := newMemJobs()
	block := make(chan struct{})
	manager := newTestManager(store, func(Job) Target { return &blockingTarget{release: block} }, 2)
	job, _ := manager.Start(context.Background(), jobFor("p1", "orders"))
	other, _ := manager.Start(context.Background(), jobFor("p2", "orders"))
	waitFor(t, "both running", func() bool { return store.status(job.ID) == StatusRunning && store.status(other.ID) == StatusRunning })
	manager.StopProject("p1")
	waitFor(t, "p1 stopped", func() bool { return store.status(job.ID) == StatusStopped })
	if store.status(other.ID) != StatusRunning {
		t.Fatal("another project's job was stopped")
	}
	close(block)
	manager.Wait()
}

func TestManagerRecoverRunsWhatAStoppedProcessLeft(t *testing.T) {
	store := newMemJobs()
	left, _ := store.Create(context.Background(), jobFor("p1", "orders"))
	store.stale = []Job{left}
	manager := newTestManager(store, func(Job) Target { return &fakeTarget{max: 5, size: 10} }, 2)
	if err := manager.Recover(context.Background(), time.Minute); err != nil {
		t.Fatal(err)
	}
	manager.Wait()
	if got := store.status(left.ID); got != StatusDone {
		t.Fatalf("status %s", got)
	}
}

// blockingTarget holds a job in its first batch until released or cancelled.
type blockingTarget struct{ release chan struct{} }

func (b *blockingTarget) KeyRange(context.Context) (string, string, bool, error) {
	return "1", "100", true, nil
}
func (b *blockingTarget) NextBound(context.Context, string, bool, string) (string, bool, error) {
	return "100", true, nil
}
func (b *blockingTarget) Apply(ctx context.Context, _ string, _ bool, _ string) (int64, error) {
	select {
	case <-b.release:
		return 100, nil
	case <-ctx.Done():
		return 0, ctx.Err()
	}
}
func (b *blockingTarget) IsLockTimeout(error) bool { return false }

func TestManagerStopProjectAlsoAsksOtherReplicasToStop(t *testing.T) {
	store := newMemJobs()
	live, _ := store.Create(context.Background(), jobFor("p1", "orders"))
	manager := newTestManager(store, func(Job) Target { return &fakeTarget{max: 5, size: 10} }, 2)
	manager.StopProject("p1")
	if stop, _ := store.StopRequested(context.Background(), live.ID); !stop {
		t.Fatal("a job another replica runs is told to stop through the store")
	}
}

func TestManagerStopsRunsWhenTheFeatureGoesOff(t *testing.T) {
	store := newMemJobs()
	var on atomic.Bool
	on.Store(true)
	manager := newTestManager(store, func(Job) Target { return &fakeTarget{max: 100000, size: 1} }, 2)
	manager.SetEnabled(on.Load)
	job, _ := manager.Start(context.Background(), jobFor("p1", "orders"))
	on.Store(false)
	manager.Wait()
	if got := store.status(job.ID); got != StatusStopped {
		t.Fatalf("status %s", got)
	}
}

func TestManagerDoesNotRunTheSameJobTwiceInOneProcess(t *testing.T) {
	store := newMemJobs()
	block := make(chan struct{})
	var calls atomic.Int32
	manager := newTestManager(store, func(Job) Target { calls.Add(1); return &blockingTarget{release: block} }, 2)
	job, _ := manager.Start(context.Background(), jobFor("p1", "orders"))
	store.stale = []Job{job}
	if err := manager.Recover(context.Background(), time.Minute); err != nil {
		t.Fatal(err)
	}
	close(block)
	manager.Wait()
	if calls.Load() != 1 {
		t.Fatalf("the job started %d times", calls.Load())
	}
}
