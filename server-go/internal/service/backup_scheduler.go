package service

import (
	"context"
	"fmt"
	"log"
	"sync"
	"time"

	"github.com/robfig/cron/v3"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// BackupSchedulerConfig wires the scheduler's collaborators.
type BackupSchedulerConfig struct {
	Schedules storage.BackupScheduleStore
	Backups   *BackupService
	Lock      storage.LeaderLock
	// Due, when set, keeps each project's backup row in the shared due-work
	// table in step with its schedule (EXC-424).
	Due storage.DueWorkStore
	// DueRequired says the dispatcher fires backups, so a row that cannot be
	// armed fails the save; otherwise the table is a copy kept warm and its
	// errors are logged.
	DueRequired bool
	// Now is the clock; defaults to time.Now.
	Now func() time.Time
	// Logger is optional; defaults to the std log package.
	Logger *log.Logger
}

// BackupScheduler runs scheduled backups. It loads the persistent
// schedule on Start and replays each row into a robfig/cron job.
// New registrations are persisted then live-added without a restart.
type BackupScheduler struct {
	store      storage.BackupScheduleStore
	backups    *BackupService
	leadership *Leadership
	logger     *log.Logger
	due        storage.DueWorkStore
	dueNeeded  bool
	now        func() time.Time

	mu     sync.Mutex
	cron   *cron.Cron
	jobs   map[string]scheduledJob // projectID → its cron entry
	parser cron.Parser
	// checkSchedule is the rule a registered schedule must meet: the same
	// five-field, at-most-hourly format the Kubernetes route takes.
	checkSchedule func(string) error

	// running is true between Start and Stop; serialises double-start.
	running bool

	// reconcileEvery is how often the schedules are read again; zero is
	// defaultReconcileEvery.
	reconcileEvery time.Duration
	stopReconcile  chan struct{}
	reconcileDone  chan struct{}
}

// scheduledJob is one project's cron entry and the spec it was built from, so a
// schedule whose cron changed through another replica is noticed.
type scheduledJob struct {
	id   cron.EntryID
	spec string
}

// defaultReconcileEvery is how often each replica compares its cron entries
// with the schedule table. A schedule saved or deleted through any replica
// reaches the leader within this time.
const defaultReconcileEvery = time.Minute

func NewBackupScheduler(c BackupSchedulerConfig) *BackupScheduler {
	logger := c.Logger
	if logger == nil {
		logger = log.Default()
	}
	now := c.Now
	if now == nil {
		now = time.Now
	}
	return &BackupScheduler{
		due:           c.Due,
		dueNeeded:     c.DueRequired,
		now:           now,
		store:         c.Schedules,
		backups:       c.Backups,
		leadership:    NewLeadership(c.Lock),
		logger:        logger,
		jobs:          make(map[string]scheduledJob),
		parser:        cron.NewParser(cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow | cron.Descriptor),
		checkSchedule: k8s.ValidateBackupSchedule,
	}
}

// Register persists a schedule and adds it to the running cron.
func (s *BackupScheduler) Register(ctx context.Context, sched *domain.BackupSchedule) error {
	if err := s.checkSchedule(sched.Cron); err != nil {
		return err
	}
	if err := s.store.UpsertSchedule(ctx, sched); err != nil {
		return fmt.Errorf("persist schedule: %w", err)
	}
	if err := s.rearmDue(ctx, sched); err != nil {
		if s.dueNeeded {
			return err
		}
		s.logger.Printf("scheduler: keep the due-work row of %s: %v", sched.ProjectID, err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cron != nil {
		s.replaceJobLocked(sched)
	}
	return nil
}

// Unregister removes the schedule from the store and the live cron.
func (s *BackupScheduler) Unregister(ctx context.Context, projectID string) error {
	if err := s.store.DeleteSchedule(ctx, projectID); err != nil {
		return err
	}
	dueErr := s.dropDue(ctx, projectID)
	s.mu.Lock()
	if job, ok := s.jobs[projectID]; ok {
		s.cron.Remove(job.id)
		delete(s.jobs, projectID)
	}
	s.mu.Unlock()
	if dueErr != nil && s.dueNeeded {
		return dueErr
	}
	if dueErr != nil {
		s.logger.Printf("scheduler: drop the due-work row of %s: %v", projectID, dueErr)
	}
	return nil
}

func (s *BackupScheduler) dropDue(ctx context.Context, projectID string) error {
	if s.due == nil {
		return nil
	}
	if err := s.due.DeleteDueWork(ctx, storage.DueBackup, projectID); err != nil {
		return fmt.Errorf("drop due backup: %w", err)
	}
	return nil
}

// rearmDue points the project's due-work row at the schedule's next fire in one
// statement, or removes it when the schedule does not run. Replacing the row
// (rather than only moving it sooner) is what lets a schedule be re-timed to a
// later hour.
func (s *BackupScheduler) rearmDue(ctx context.Context, sched *domain.BackupSchedule) error {
	if s.due == nil {
		return nil
	}
	if !sched.Enabled {
		if err := s.due.DeleteDueWork(ctx, storage.DueBackup, sched.ProjectID); err != nil {
			return fmt.Errorf("drop due backup: %w", err)
		}
		return nil
	}
	parsed, err := s.parser.Parse(sched.Cron)
	if err != nil {
		return fmt.Errorf("schedule %q: %w", sched.Cron, err)
	}
	now := s.now()
	if err := s.due.ArmDueWork(ctx, storage.DueBackup, sched.ProjectID, parsed.Next(now), now); err != nil {
		return fmt.Errorf("arm due backup: %w", err)
	}
	return nil
}

// Start initialises the cron runtime and replays persistent schedules.
// Idempotent: subsequent calls are no-ops.
func (s *BackupScheduler) Start(ctx context.Context) error {
	s.mu.Lock()
	if s.running {
		s.mu.Unlock()
		return nil
	}
	s.cron = cron.New(cron.WithParser(s.parser))
	s.running = true
	s.mu.Unlock()

	if err := s.Reconcile(ctx); err != nil {
		return fmt.Errorf("list schedules: %w", err)
	}

	s.cron.Start()
	s.startReconcileLoop()
	return nil
}

// Reconcile makes the cron entries match the schedule table: it adds the
// schedules saved through another replica, rebinds those whose cron changed and
// drops those deleted or disabled. Every replica does it, so whichever one
// leads holds every schedule. A table that cannot be read changes nothing.
func (s *BackupScheduler) Reconcile(ctx context.Context) error {
	schedules, err := s.store.ListEnabledSchedules(ctx)
	if err != nil {
		return err
	}
	wanted := make(map[string]struct{}, len(schedules))
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cron == nil {
		return nil
	}
	for i := range schedules {
		sched := &schedules[i]
		wanted[sched.ProjectID] = struct{}{}
		if job, ok := s.jobs[sched.ProjectID]; ok && job.spec == sched.Cron {
			continue
		}
		s.replaceJobLocked(sched)
	}
	for projectID, job := range s.jobs {
		if _, ok := wanted[projectID]; !ok {
			s.cron.Remove(job.id)
			delete(s.jobs, projectID)
		}
	}
	return nil
}

func (s *BackupScheduler) startReconcileLoop() {
	every := s.reconcileEvery
	if every <= 0 {
		every = defaultReconcileEvery
	}
	stop, done := make(chan struct{}), make(chan struct{})
	s.mu.Lock()
	s.stopReconcile, s.reconcileDone = stop, done
	s.mu.Unlock()
	go func() {
		defer close(done)
		ticker := time.NewTicker(every)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
				ctx, cancel := context.WithTimeout(context.Background(), scheduleReconcileTimeout)
				if err := s.Reconcile(ctx); err != nil {
					s.logger.Printf("scheduler: reconcile schedules: %v", err)
				}
				cancel()
			}
		}
	}()
}

// scheduleReconcileTimeout bounds one read of the schedule table.
const scheduleReconcileTimeout = 30 * time.Second

// Stop tears down the cron runtime cleanly.
func (s *BackupScheduler) Stop() {
	s.mu.Lock()
	if !s.running {
		s.mu.Unlock()
		return
	}
	stop, done := s.stopReconcile, s.reconcileDone
	s.mu.Unlock()
	if stop != nil {
		close(stop)
		<-done
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stopReconcile, s.reconcileDone = nil, nil
	if s.cron != nil {
		ctx := s.cron.Stop()
		<-ctx.Done()
		s.cron = nil
	}
	s.jobs = make(map[string]scheduledJob)
	s.running = false
	// Hand the claim back so another replica leads immediately, rather than
	// waiting for this process's session to be reaped.
	if err := s.leadership.Close(context.Background()); err != nil {
		s.logger.Printf("scheduler: stand down: %v", err)
	}
}

// JobCount returns the number of cron entries currently registered.
// Used by tests to assert replay-after-restart works correctly.
func (s *BackupScheduler) JobCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.jobs)
}

// JobSpec is the cron spec a project's entry fires on, or "" with none.
func (s *BackupScheduler) JobSpec(projectID string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.jobs[projectID].spec
}

// replaceJobLocked re-binds the cron entry for a project. Caller
// must hold s.mu.
func (s *BackupScheduler) replaceJobLocked(sched *domain.BackupSchedule) {
	if job, ok := s.jobs[sched.ProjectID]; ok {
		s.cron.Remove(job.id)
		delete(s.jobs, sched.ProjectID)
	}
	if !sched.Enabled || s.cron == nil {
		return
	}
	projectID := sched.ProjectID
	id, err := s.cron.AddFunc(sched.Cron, func() { s.fireOne(projectID) })
	if err != nil {
		s.logger.Printf("scheduler: failed to add cron for %s: %v", projectID, err)
		return
	}
	s.jobs[projectID] = scheduledJob{id: id, spec: sched.Cron}
}

// fireOne is the per-project tick. It checks leadership before
// invoking the backup so multiple replicas don't double-fire.
func (s *BackupScheduler) fireOne(projectID string) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()

	acquired, err := s.leadership.IsLeader(ctx)
	if err != nil {
		s.logger.Printf("scheduler: leader lock error for %s: %v", projectID, err)
		return
	}
	if !acquired {
		// Another replica owns the lease; sit this tick out.
		return
	}

	// Read the table again now that this replica leads: a schedule deleted, disabled
	// or re-timed since this entry was built (through another replica) must not fire.
	current, err := s.store.GetSchedule(ctx, projectID)
	if err != nil {
		s.logger.Printf("scheduler: re-read schedule of %s, not firing: %v", projectID, err)
		return
	}
	if current == nil || !current.Enabled {
		return
	}
	if built := s.JobSpec(projectID); built != "" && built != current.Cron {
		return // re-timed elsewhere: the next reconcile rebinds the entry
	}

	if _, err := s.backups.TriggerScheduledBackup(ctx, projectID); err != nil {
		s.logger.Printf("scheduler: backup trigger %s failed: %v", projectID, err)
	}
}
