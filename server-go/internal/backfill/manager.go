package backfill

import (
	"context"
	"errors"
	"sync"
	"time"
)

// Errors a Store or Manager returns for the caller to map to a response.
var (
	ErrJobNotFound  = errors.New("backfill not found")
	ErrJobActive    = errors.New("this table already has a backfill running")
	ErrTooMany      = errors.New("this project already has the most backfills it may run at once")
	ErrNotResumable = errors.New("only a stopped or failed backfill can be resumed")
)

// Job is one backfill as saved: what to run and where it is.
type Job struct {
	ID            string
	ProjectID     string
	Dialect       Dialect
	Plan          Plan
	Statement     string // the user's UPDATE as given
	Pause         time.Duration
	Progress      Progress
	StopRequested bool
	CreatedBy     string
	CreatedAt     time.Time
	UpdatedAt     time.Time
}

// Active says the job still holds its table.
func (j Job) Active() bool {
	return j.Progress.Status == StatusRunning || j.Progress.Status == StatusWaiting || j.Progress.Status == ""
}

// JobStore keeps jobs in the platform database. Every lookup carries the
// project, so one project can never reach another's job.
type JobStore interface {
	Create(ctx context.Context, job Job) (Job, error)
	Get(ctx context.Context, projectID, id string) (Job, error)
	List(ctx context.Context, projectID string) ([]Job, error)
	// Save records progress and counts as the owner's heartbeat.
	Save(ctx context.Context, id string, progress Progress) error
	RequestStop(ctx context.Context, projectID, id string) error
	StopRequested(ctx context.Context, id string) (bool, error)
	// Reopen makes a stopped or failed job running again and clears its stop request.
	Reopen(ctx context.Context, projectID, id string) (Job, error)
	// ClaimStale takes the active jobs nobody has saved for olderThan.
	ClaimStale(ctx context.Context, olderThan time.Duration) ([]Job, error)
}

// Manager runs jobs in this process and finds the ones a stopped process left.
type Manager struct {
	store       JobStore
	newTarget   func(Job) Target
	options     Options
	maxPerOwner int

	mu      sync.Mutex
	running map[string]context.CancelFunc
	group   sync.WaitGroup
	newRun  func() (context.Context, context.CancelFunc)
}

// NewManager makes a manager whose jobs end when base ends.
func NewManager(base context.Context, store JobStore, newTarget func(Job) Target, options Options, maxPerProject int) *Manager {
	return &Manager{store: store, newTarget: newTarget, options: options, maxPerOwner: maxPerProject,
		running: map[string]context.CancelFunc{},
		newRun:  func() (context.Context, context.CancelFunc) { return context.WithCancel(base) }}
}

// Start saves job and runs it. A second job on the same table, or more than
// the project's share, is refused.
func (m *Manager) Start(ctx context.Context, job Job) (Job, error) {
	if err := job.Plan.Validate(); err != nil {
		return Job{}, err
	}
	jobs, err := m.store.List(ctx, job.ProjectID)
	if err != nil {
		return Job{}, err
	}
	if m.activeIn(jobs) >= m.maxPerOwner {
		return Job{}, ErrTooMany
	}
	job.Progress = Progress{Status: StatusRunning}
	created, err := m.store.Create(ctx, job)
	if err != nil {
		return Job{}, err
	}
	m.launch(created)
	return created, nil
}

func (m *Manager) activeIn(jobs []Job) int {
	count := 0
	for _, job := range jobs {
		if job.Active() {
			count++
		}
	}
	return count
}

// Stop asks the job to stop after its current batch; the same request is
// seen by whichever process runs it.
func (m *Manager) Stop(ctx context.Context, projectID, id string) error {
	if err := m.store.RequestStop(ctx, projectID, id); err != nil {
		return err
	}
	return nil
}

// Resume runs a stopped or failed job again from its last committed batch.
func (m *Manager) Resume(ctx context.Context, projectID, id string) (Job, error) {
	job, err := m.store.Reopen(ctx, projectID, id)
	if err != nil {
		return Job{}, err
	}
	m.launch(job)
	return job, nil
}

// StopProject ends this process's jobs of a project at once, for a pause,
// a deletion or a credential change: each keeps its place and can resume.
func (m *Manager) StopProject(projectID string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for key, cancel := range m.running {
		if projectOf(key) == projectID {
			cancel()
		}
	}
}

// Recover runs the jobs a stopped process left active.
func (m *Manager) Recover(ctx context.Context, olderThan time.Duration) error {
	jobs, err := m.store.ClaimStale(ctx, olderThan)
	for _, job := range jobs {
		m.launch(job)
	}
	return err
}

// Wait blocks until every job of this process has ended.
func (m *Manager) Wait() { m.group.Wait() }

func (m *Manager) launch(job Job) {
	runCtx, cancel := m.newRun()
	key := job.ProjectID + "/" + job.ID
	m.mu.Lock()
	m.running[key] = cancel
	m.mu.Unlock()
	m.group.Add(1)
	go func() {
		defer m.group.Done()
		defer func() {
			cancel()
			m.mu.Lock()
			delete(m.running, key)
			m.mu.Unlock()
		}()
		options := m.options
		options.Pause = job.Pause
		_, _ = Run(runCtx, m.newTarget(job), jobProgress{store: m.store, id: job.ID}, job.Progress, options)
	}()
}

func projectOf(key string) string {
	for at := 0; at < len(key); at++ {
		if key[at] == '/' {
			return key[:at]
		}
	}
	return key
}

// jobProgress adapts a JobStore to the Store one run reads and writes.
type jobProgress struct {
	store JobStore
	id    string
}

func (j jobProgress) Save(ctx context.Context, progress Progress) error {
	return j.store.Save(ctx, j.id, progress)
}

func (j jobProgress) StopRequested(ctx context.Context) (bool, error) {
	return j.store.StopRequested(ctx, j.id)
}
