package service

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"runtime/debug"
	"sync"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/orgguard"
	"github.com/excalibase/provisioning-poc/internal/pgkeepalive"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/storagebudget"
)

// RestoreStep is one named stage in a restore. Each step runs at most
// once per RestoreJob and writes its name into restore_jobs.current_step
// before running so platform restarts mid-flight are observable.
type RestoreStep struct {
	Name string
	Run  func(ctx context.Context, j *domain.RestoreJob) error
}

// StepFn is sugar for use sites that want to inline a step.
type StepFn func(ctx context.Context, j *domain.RestoreJob) error

// RestoreOrchestrator runs the multi-step restore pipeline against
// a registered set of RestoreSteps. Steps are run sequentially; the
// first failure marks the RestoreJob FAILED and stops further steps.
//
// RestoreFromBackup returns RUNNING immediately and the goroutine drives
// the steps. That goroutine is the only thing driving a job, so a platform
// restart abandons every RUNNING job — SweepStale fails them at boot.
type RestoreOrchestrator struct {
	jobs     storage.RestoreJobStore
	logger   *log.Logger
	instance string
	// heartbeat is how often a driving job proves it is alive; stale is how
	// long a job may go unheard before another replica may fail it. stale is
	// several heartbeats so a slow write or a brief pause is not mistaken
	// for a dead process.
	heartbeat time.Duration
	stale     time.Duration
	now       func() time.Time
	after     func(time.Duration) <-chan time.Time
	instances storage.InstanceStore
	slots     RestoreSlotSource
	// orgGuard refuses a restore or copy for a suspended owner's organisation (EXC-845); nil allows all.
	orgGuard *orgguard.Guard

	// settler removes what an abandoned restore into a new project made (EXC-1036); nil keeps the older sweep.
	settler RestoreTargetSettler
	// looks are the first sightings of silent heartbeats (see sweepSettling); memory only.
	looksMu sync.Mutex
	looks   map[string]restoreLook

	mu    sync.Mutex
	steps []RestoreStep
}

// RestoreOrchestratorConfig wires the collaborators. InstanceID, Heartbeat,
// Stale and Now have working defaults; tests override them.
type RestoreOrchestratorConfig struct {
	Jobs   storage.RestoreJobStore
	Logger *log.Logger
	// InstanceID names this platform process in restore_jobs.owner. It must
	// differ between replicas; the default is generated per process.
	InstanceID string
	// Instances is where a swept job's target project is told its restore
	// was interrupted. Optional: without it the job is still failed.
	Instances storage.InstanceStore
	// Slots says how many projects an organisation may hold. A restore into
	// a new project takes its slot when it starts and is refused without it.
	Slots     RestoreSlotSource
	Heartbeat time.Duration
	Stale     time.Duration
	Now       func() time.Time
	// After is the orchestrator's only sleep, used to space retries of a
	// job write the store could not accept. Injected so tests never wait.
	After func(time.Duration) <-chan time.Time
}

// defaultRestoreHeartbeat / defaultRestoreHeartbeatStale: a driver proves it
// is alive every 15s, and a job is only judged abandoned after 90s of
// silence — six missed heartbeats. The gap is deliberately wide: failing a
// restore that is actually running is worse than failing one late, because
// the caller retries and ends up building the project twice.
const (
	defaultRestoreHeartbeat      = 15 * time.Second
	defaultRestoreHeartbeatStale = 90 * time.Second
	// defaultRestoreWriteAttempts / Backoff bound the retry of a job write
	// the store could not accept. Short: the write is bookkeeping, and the
	// heartbeat is the thing that decides ownership.
	defaultRestoreWriteAttempts = 3
	defaultRestoreWriteBackoff  = time.Second
)

func NewRestoreOrchestrator(c RestoreOrchestratorConfig) *RestoreOrchestrator {
	logger := c.Logger
	if logger == nil {
		logger = log.Default()
	}
	instance := c.InstanceID
	if instance == "" {
		instance = newInstanceID()
	}
	beat := c.Heartbeat
	if beat == 0 {
		beat = defaultRestoreHeartbeat
	}
	stale := c.Stale
	if stale == 0 {
		stale = defaultRestoreHeartbeatStale
	}
	now := c.Now
	if now == nil {
		now = time.Now
	}
	after := c.After
	if after == nil {
		after = time.After
	}
	return &RestoreOrchestrator{
		jobs: c.Jobs, logger: logger, instance: instance, instances: c.Instances, slots: c.Slots,
		heartbeat: beat, stale: stale, now: now, after: after,
	}
}

// newInstanceID names this process in the jobs it owns. It only has to be
// unique among the replicas running at one time.
func newInstanceID() string {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("instance-%d", time.Now().UnixNano())
	}
	return "instance-" + hex.EncodeToString(b)
}

// SetSteps replaces the step pipeline. Order matters — steps run
// in slice order. Tests use this to inject deterministic fakes.
// SetOrgGuard makes Start refuse a suspended owner's organisation.
func (o *RestoreOrchestrator) SetOrgGuard(guard *orgguard.Guard) { o.orgGuard = guard }

func (o *RestoreOrchestrator) SetSteps(steps []RestoreStep) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.steps = steps
}

// Start submits a new RestoreJob and kicks off the async run. Returns
// a snapshot of the job row immediately — caller polls via Get to
// track progress. The async goroutine works on its own copy of the
// job so the snapshot returned to the caller is safe to read without
// synchronisation.
func (o *RestoreOrchestrator) Start(ctx context.Context, source *domain.DatabaseInstance, req domain.RestoreRequest) (*domain.RestoreJob, error) {
	if err := o.orgGuard.CheckProject(ctx, source.ProjectID); err != nil {
		return nil, err
	}
	if err := req.Validate(); err != nil {
		return nil, err
	}
	if req.TargetProjectID == "" {
		return nil, ErrTargetProjectIDMissing
	}
	if req.InPlace() && req.TargetProjectID != source.ProjectID {
		return nil, ErrInPlaceTargetMismatch
	}
	kind, value := req.RestoreTargetKind()
	job := domain.RestoreJob{
		ID:              newRestoreJobID(),
		SourceProjectID: source.ProjectID,
		NewProjectID:    req.TargetProjectID,
		NewProjectName:  req.NewProjectName,
		Mode:            req.ModeOrDefault(),
		Status:          domain.RestoreStatusRunning,
		TargetKind:      kind,
		TargetValue:     value,
		Request:         req,
		Owner:           o.instance,
	}
	slot, refuse, err := o.slotFor(ctx, source, job.Mode)
	if err != nil {
		return nil, err
	}
	if err := o.jobs.StartRestoreJob(ctx, &job, slot); err != nil {
		switch {
		case errors.Is(err, storage.ErrRestoreAlreadyRunning):
			return nil, err
		case errors.Is(err, storage.ErrOrgProjectLimitReached):
			refuse.Holders = orgSlotHolders(o.instances, source.OrgID)
			return nil, refuse
		}
		return nil, fmt.Errorf("persist restore job: %w", err)
	}

	// Hand the goroutine a separate copy so the caller's snapshot
	// stays immutable. UpsertRestoreJob mutates the struct (sets
	// CreatedAt / UpdatedAt) so we re-copy after persisting.
	worker := job
	go o.drive(context.Background(), &worker)
	snapshot := job
	return &snapshot, nil
}

// RestoreSlotSource reads the project limit of an organisation's current
// plan; zero or less is unlimited. *ProvisioningService implements it.
type RestoreSlotSource interface {
	OrgProjectLimit(ctx context.Context, orgID string) (int, domain.TierType, error)
}

// slotFor is the slot a restore takes when it starts, and the refusal the
// caller is given when there is none. A restore into a new project creates
// one, so it holds its slot from submission rather than from registration
// minutes later (EXC-639); an in-place restore keeps its project and takes
// none.
func (o *RestoreOrchestrator) slotFor(ctx context.Context, source *domain.DatabaseInstance, mode string) (storage.ProjectSlot, *OrgProjectLimitError, error) {
	if mode == domain.RestoreModeInPlace {
		return storage.ProjectSlot{}, nil, nil
	}
	if o.slots == nil {
		return storage.ProjectSlot{}, nil, ErrOrgCapacityNotConfigured
	}
	limit, tier, err := o.slots.OrgProjectLimit(ctx, source.OrgID)
	if err != nil {
		return storage.ProjectSlot{}, nil, err
	}
	refuse := &OrgProjectLimitError{Limit: limit, Tier: tier}
	return storage.ProjectSlot{OrgID: source.OrgID, MaxProjects: limit}, refuse, nil
}

// Get retrieves a restore job by id, within the project polling for it.
func (o *RestoreOrchestrator) Get(ctx context.Context, projectID, id string) (*domain.RestoreJob, error) {
	job, err := o.jobs.FindRestoreJob(ctx, projectID, id)
	if err != nil || job == nil {
		return job, err
	}
	return o.asOfNow(job), nil
}

// What a job says once the database its restore left closed is no longer held closed: a project that is not
// running since, paused among them, is told only what the restore did.
const (
	restoreChangedNothingSaid = "the restore did not start and nothing was changed."
	restoreReopenedSaid       = restoreChangedNothingSaid + " The database is open again"
)

// asOfNow is job without its claim that the database is not open yet, once the project is no longer RESTORING: the job was
// written when that was true, and the reopening may come before or after it (EXC-1219). A project that cannot
// be read proves nothing, so the job stands.
func (o *RestoreOrchestrator) asOfNow(job *domain.RestoreJob) *domain.RestoreJob {
	if o.instances == nil || job.Mode != domain.RestoreModeInPlace || job.FailureReason != RestoreWritesStillStopped {
		return job
	}
	row, err := o.instances.FindByProjectID(job.NewProjectID)
	if err != nil || row == nil || row.Status == string(domain.StatusRestoring) {
		return job
	}
	now := *job
	now.FailureReason = restoreChangedNothingSaid
	if domain.IsActive(row.Status) {
		now.FailureReason = restoreReopenedSaid
	}
	return &now
}

// ErrInPlaceTargetMismatch refuses an in-place restore aimed at a project
// other than the one it was asked on.
var ErrInPlaceTargetMismatch = errors.New("restore: an in-place restore replaces the project it was asked on")

// abandonedRestoreReason is what a caller sees on a job whose driver died.
// A restore cannot be resumed by observation: the only place that knew how
// far it got is the goroutine that is gone, and the target project it was
// building was never activated, so nothing usable was left behind. Marking
// the job FAILED lets the user re-trigger, which is a clean start.
const abandonedRestoreReason = "the process running this restore stopped responding; start it again"

// restoreInterruptedStep and RestoreInterruptedReason are what the target
// project carries after its restore was abandoned. The project is left in
// RESTORING on purpose: that is what stops it being served, and it is also
// what lets it be deleted. Deleting it here instead would destroy resources
// on the strength of a missed heartbeat.
const (
	restoreInterruptedStep   = domain.RestoreStepRestoreStopped
	RestoreInterruptedReason = "the restore that was building this project was interrupted and cannot be resumed; delete this project and start the restore again"
	// InPlaceInterruptedReason is the in-place form: the project is the one
	// that was being replaced, and its data from before is in the backup the
	// restore took first.
	InPlaceInterruptedReason = "the restore replacing this project's database was interrupted; restore again from Backups — the backup the restore took before replacing anything holds the data as it was then"
	// InPlaceInterruptedReasonBefore is how it read before EXC-1219; rows
	// written then still hold it.
	InPlaceInterruptedReasonBefore = "the restore replacing this project's database was interrupted; restore again from Backups — the backup taken just before the restore holds the data as it was"
)

// SweepAbandoned fails every RUNNING job whose owner has gone silent. It runs
// at boot and on a timer under leadership, so a job orphaned by a crashed
// replica is failed without waiting for the next restart.
//
// It never touches a job this process owns, nor one whose heartbeat is still
// fresh. That is what makes it safe during a rolling deploy: a restarting
// replica sees its peers' restores as live and leaves them running.
func (o *RestoreOrchestrator) SweepAbandoned(ctx context.Context) error {
	finder, ok := o.jobs.(storage.AbandonedRestoreJobs)
	if ok && o.settler != nil {
		return o.sweepSettling(ctx, finder)
	}
	failed, err := o.jobs.FailAbandonedRestoreJobs(ctx, o.instance, o.stale, abandonedRestoreReason)
	if err != nil {
		return fmt.Errorf("fail abandoned restore jobs: %w", err)
	}
	for _, job := range failed {
		o.logger.Printf("restore %s: owner stopped responding for %s; marked FAILED", job.ID, o.stale)
		countFailedRestore(&job, nil)
		o.markTargetInterrupted(job)
	}
	return nil
}

// SetTargetSettler makes the sweep remove what an abandoned restore into a new project made before it fails
// the job. Without one, or on a store that cannot look before it fails, the sweep fails the job and marks the target.
func (o *RestoreOrchestrator) SetTargetSettler(s RestoreTargetSettler) { o.settler = s }

// restoreLook is the first time a silent heartbeat was seen: the same owner, the same stamp.
type restoreLook struct {
	owner, stamp string
	first        time.Time
}

// sweepSettling looks at the jobs whose heartbeat is old. An old heartbeat alone is not death: after an outage
// of the platform database every live job has one until its owner beats again. A job is taken for dead only
// when a later look, at least restoreSilenceMargin after the first, finds the same stamp, and every look in
// between was answered by the database. The first look is kept in memory only; a restart starts over.
func (o *RestoreOrchestrator) sweepSettling(ctx context.Context, finder storage.AbandonedRestoreJobs) error {
	jobs, err := finder.FindAbandonedRestoreJobs(ctx, o.instance, o.stale)
	o.looksMu.Lock()
	if err != nil {
		// A look that was not answered says nothing, and neither does the silence around it.
		o.looks = nil
		o.looksMu.Unlock()
		return fmt.Errorf("find abandoned restore jobs: %w", err)
	}
	dead := o.confirmedSilent(jobs)
	o.looksMu.Unlock()
	for _, job := range dead {
		o.settleAbandoned(ctx, finder, job)
	}
	return nil
}

// restoreSilenceMargin is how long the same heartbeat stamp must stay unchanged between two looks before its job
// counts as dead: two beat intervals, plus two pgkeepalive.UnackedTimeout. After a platform database failover a
// live owner's first beat can come late: its pooled connection to the vanished server gives up only after
// UnackedTimeout, and database/sql may try a second dead connection before a fresh one. The constant is used, not
// its value, so the margin follows it (80 s with the default 15 s beat).
func restoreSilenceMargin(heartbeat time.Duration) time.Duration {
	return 2*heartbeat + 2*pgkeepalive.UnackedTimeout
}

// confirmedSilent records this look and returns the jobs whose silence it confirms. looksMu is held.
func (o *RestoreOrchestrator) confirmedSilent(jobs []domain.RestoreJob) []domain.RestoreJob {
	now := o.now()
	seen := make(map[string]restoreLook, len(jobs))
	var dead []domain.RestoreJob
	for _, job := range jobs {
		prev, known := o.looks[job.ID]
		if !known || prev.owner != job.Owner || prev.stamp != job.HeartbeatAt {
			seen[job.ID] = restoreLook{owner: job.Owner, stamp: job.HeartbeatAt, first: now}
			continue
		}
		seen[job.ID] = prev
		if now.Sub(prev.first) >= restoreSilenceMargin(o.heartbeat) {
			dead = append(dead, job)
		}
	}
	o.looks = seen
	return dead
}

// fencedBy is the owner a job is given while a sweep removes what it made.
func (o *RestoreOrchestrator) fencedBy() string { return "settling-" + o.instance }

// settleAbandoned takes a silent job from its owner (a write that lands only while its heartbeat is still the
// stamp seen), removes what a restore into a new project made, and only then ends the job. The job stays
// RUNNING while that is done, so a removal that fails is found again by the next pass, here or on another pod.
func (o *RestoreOrchestrator) settleAbandoned(ctx context.Context, finder storage.AbandonedRestoreJobs, job domain.RestoreJob) {
	fenced, err := finder.FenceRestoreJob(ctx, job.ID, job.Owner, job.HeartbeatAt, o.fencedBy())
	switch {
	case err != nil:
		o.logger.Printf("restore %s: take the silent job from %s: %v", job.ID, job.Owner, err)
		return
	case !fenced:
		o.logger.Printf("restore %s: its owner beat again; left running", job.ID)
		return
	}
	status, reason := domain.RestoreStatusFailed, abandonedRestoreReason
	if job.Mode != domain.RestoreModeInPlace {
		served, err := o.settler.SettleAbandonedRestore(ctx, job)
		if err != nil {
			o.logger.Printf("restore %s: settle the abandoned target %s (tried again by the next pass): %v", job.ID, job.NewProjectID, err)
			return
		}
		status, reason = domain.RestoreStatusFailed, abandonedNewProjectReason
		if served {
			status, reason = domain.RestoreStatusCompleted, ""
		}
	}
	ended, err := finder.SettleFencedRestoreJob(ctx, job.ID, o.fencedBy(), status, reason)
	switch {
	case err != nil:
		o.logger.Printf("restore %s: end the settled job (tried again by the next pass): %v", job.ID, err)
	case !ended:
		o.logger.Printf("restore %s: another pod took the settling over", job.ID)
	default:
		o.logger.Printf("restore %s: owner stopped responding for %s; ended %s", job.ID, o.stale, status)
		if status == domain.RestoreStatusFailed {
			countFailedRestore(&job, nil)
		}
		if job.Mode == domain.RestoreModeInPlace {
			o.markTargetInterrupted(job)
		}
	}
}

// markTargetInterrupted leaves the reason on the project the restore was
// building, so the user reading GET /api/provision/{id} is told what
// happened and what to do — rather than finding a project stuck in RESTORING
// with nothing to explain it.
func (o *RestoreOrchestrator) markTargetInterrupted(job domain.RestoreJob) {
	if o.instances == nil || job.NewProjectID == "" {
		return
	}
	reason := RestoreInterruptedReason
	if job.Mode == domain.RestoreModeInPlace {
		reason = InPlaceInterruptedReason
		row, err := o.instances.FindByProjectID(job.NewProjectID)
		read := err == nil && row != nil
		// Nothing was replaced: the recovery pass opens the database and
		// returns the project (EXC-1219).
		if read && (closing(row) || row.FailureReason == RestoreWritesStillStopped) {
			return
		}
		// A row that already names a way back keeps naming it.
		if read && firstNamedBackup(row.FailureReason) != "" {
			reason = row.FailureReason
		}
		if read && replacingDatabase(row) {
			reason = withLaterRows(reason)
		}
	}
	err := o.instances.RecordRestoreInterrupted(job.NewProjectID, restoreInterruptedStep, reason)
	switch {
	case err == nil:
	case errors.Is(err, storage.ErrProjectNotRestoring), errors.Is(err, storage.ErrProjectNotFound):
		// The target finished, was already deleted, or was never created.
		// Nothing to say on it.
	default:
		o.logger.Printf("restore %s: mark target %s interrupted: %v", job.ID, job.NewProjectID, err)
	}
}

// SweepStale is the boot-time name for SweepAbandoned.
func (o *RestoreOrchestrator) SweepStale(ctx context.Context) error {
	return o.SweepAbandoned(ctx)
}

// StartSweeper runs SweepAbandoned on a timer for as long as this process is
// the leader, so an orphaned job is failed while the platform is up rather
// than at the next restart. Returns a function that stops the sweeper.
func (o *RestoreOrchestrator) StartSweeper(ctx context.Context, leader LeaderChecker, every time.Duration) func() {
	ctx, cancel := context.WithCancel(ctx)
	go func() {
		ticker := time.NewTicker(every)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				o.sweepIfLeader(ctx, leader)
			}
		}
	}()
	return cancel
}

// LeaderChecker is the slice of Leadership the sweeper needs: only one
// replica should be failing other replicas' jobs at a time.
type LeaderChecker interface {
	IsLeader(ctx context.Context) (bool, error)
}

func (o *RestoreOrchestrator) sweepIfLeader(ctx context.Context, leader LeaderChecker) {
	if leader != nil {
		ok, err := leader.IsLeader(ctx)
		if err != nil {
			o.logger.Printf("restore sweep: leadership check: %v", err)
			return
		}
		if !ok {
			return
		}
	}
	if err := o.SweepAbandoned(ctx); err != nil {
		o.logger.Printf("restore sweep: %v", err)
	}
}

// writeOutcome is what came of a conditional job write. The distinction
// between lost and unknown is the whole point: only the first is evidence.
type writeOutcome int

const (
	// writeLanded: the row was updated, so this process still owns the job.
	writeLanded writeOutcome = iota
	// writeLost: the update matched no row. Authoritative — the job is
	// terminal or belongs to someone else now.
	writeLost
	// writeUnknown: the store could not be reached. This says nothing about
	// ownership, so nothing may be destroyed on the strength of it.
	writeUnknown
)

// panicFailureReason is what a caller sees when a restore step panicked. The
// stack goes to the log; the caller gets a sentence and a way forward.
const panicFailureReason = "the restore stopped on an unexpected internal error; delete the target project and start it again"

// drive runs the job and guarantees the process survives it. A panic in any
// step would otherwise take down the whole control plane — every other
// project's provisioning, pausing and teardown runs in here too.
//
// The panicking step's own compensations cannot be reached from here: they
// live in a context inside the frame that unwound. What this can do is stop
// the lie — the job is recorded FAILED, and the target project stays
// RESTORING, which means it is not served and can be deleted.
func (o *RestoreOrchestrator) drive(ctx context.Context, j *domain.RestoreJob) {
	ctx, cancelCause := context.WithCancelCause(ctx)
	defer cancelCause(nil)
	// Losing the job is said in the cause, so a step that stops for it knows the sweep, not this process, now
	// removes what the restore made.
	cancel := func() { cancelCause(ErrRestoreJobTaken) }
	defer func() {
		r := recover()
		if r == nil {
			return
		}
		o.logger.Printf("restore %s: step %q panicked: %v\n%s", j.ID, j.CurrentStep, r, debug.Stack())
		cancelCause(nil)
		j.Status = domain.RestoreStatusFailed
		j.FailureReason = panicFailureReason
		if o.write(ctx, j, "record panic") == writeLanded {
			countFailedRestore(j, nil)
		}
	}()
	o.run(ctx, cancel, j)
}

// run executes the registered steps in order. Every write is conditional on
// this process still owning a RUNNING job.
//
// A refused write (writeLost) is evidence the job was taken, so the step's
// context is cancelled — which is what makes the adapter stop and run its
// compensations. An unreachable store (writeUnknown) is not evidence of
// anything: the run carries on where it safely can, and stops without
// compensating where it cannot, leaving the job RUNNING for the sweep to
// judge once the heartbeats stop. Nothing is ever torn down because a
// bookkeeping write failed.
func (o *RestoreOrchestrator) run(ctx context.Context, cancel context.CancelFunc, j *domain.RestoreJob) {
	o.mu.Lock()
	steps := append([]RestoreStep{}, o.steps...)
	o.mu.Unlock()

	stopBeating := o.beat(ctx, j.ID, cancel)
	defer stopBeating()

	held := func(ctx context.Context) bool {
		ok, err := o.jobs.HeartbeatRestoreJob(ctx, j.ID, o.instance)
		return err != nil || ok // a store that cannot be reached is not a loss
	}
	ctx = context.WithValue(ctx, restoreHeldKey{}, held)
	ctx = context.WithValue(ctx, restoreJobKey{}, j.ID)
	progressCtx := context.WithValue(ctx, restoreProgressKey{}, func(phase string) {
		j.CurrentStep = phase
		if o.write(ctx, j, "record phase "+phase) == writeLost {
			cancel()
		}
	})
	for _, step := range steps {
		j.CurrentStep = step.Name
		switch o.write(ctx, j, "claim step "+step.Name) {
		case writeLost:
			cancel()
			return
		case writeUnknown:
			// Bookkeeping only. Ownership is unchanged as far as anyone
			// knows, and the heartbeat is what would tell us otherwise, so
			// the restore carries on rather than being abandoned.
			o.logger.Printf("restore %s: could not record step %q; continuing", j.ID, step.Name)
		}
		if err := step.Run(progressCtx, j); err != nil {
			o.logger.Printf("restore %s: step %q failed: %v", j.ID, step.Name, err)
			j.Status = domain.RestoreStatusFailed
			j.FailureReason = publicRestoreFailure(err)
			if o.write(ctx, j, "record failure") == writeLanded {
				countFailedRestore(j, err)
			}
			return
		}
	}
	j.Status = domain.RestoreStatusCompleted
	j.CurrentStep = ""
	o.write(ctx, j, "record completion")
}

// write persists the job, retrying a store that cannot be reached. It never
// reports a loss it did not observe: an error that outlasts the retries is
// writeUnknown, not writeLost.
func (o *RestoreOrchestrator) write(ctx context.Context, j *domain.RestoreJob, what string) writeOutcome {
	var lastErr error
	for attempt := 1; attempt <= defaultRestoreWriteAttempts; attempt++ {
		ok, err := o.jobs.UpdateRunningRestoreJob(ctx, j, o.instance)
		switch {
		case err == nil && ok:
			return writeLanded
		case err == nil:
			o.logger.Printf("restore %s: %s refused; the job is no longer ours", j.ID, what)
			return writeLost
		}
		lastErr = err
		o.logger.Printf("restore %s: %s: attempt %d/%d: %v", j.ID, what, attempt, defaultRestoreWriteAttempts, err)
		if attempt == defaultRestoreWriteAttempts {
			break
		}
		select {
		case <-ctx.Done():
			return writeUnknown
		case <-o.after(time.Duration(attempt) * defaultRestoreWriteBackoff):
		}
	}
	o.logger.Printf("restore %s: %s: giving up after %d attempts (%v); leaving the job for the sweep",
		j.ID, what, defaultRestoreWriteAttempts, lastErr)
	return writeUnknown
}

// beat refreshes the job's liveness marker while a step runs, so a long wait
// is not mistaken for a dead process. Losing the job cancels the run.
func (o *RestoreOrchestrator) beat(ctx context.Context, id string, lost context.CancelFunc) func() {
	ctx, stop := context.WithCancel(ctx)
	go func() {
		ticker := time.NewTicker(o.heartbeat)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				held, err := o.jobs.HeartbeatRestoreJob(ctx, id, o.instance)
				if err != nil {
					o.logger.Printf("restore %s: heartbeat: %v", id, err)
					continue
				}
				if !held {
					o.logger.Printf("restore %s: job taken; stopping so its resources are cleaned up", id)
					lost()
					return
				}
			}
		}
	}()
	return stop
}

// ErrRestoreJobTaken stops a restore whose job was taken from it: a sweep judged its process silent and now
// removes what it made. The restore writes nothing more and removes nothing itself.
var ErrRestoreJobTaken = errors.New("the restore's job was taken over by a sweep")

// restoreHeldKey carries the check that the running job is still this process's.
type restoreHeldKey struct{}

// ConfirmRestoreHeld is asked right before a restore does what cannot be undone, making its project ACTIVE.
// It writes through the job (a conditional write that only its owner's lands), so a restore whose job was
// taken is told here, whatever its last beat was. Outside a restore job it is nil.
func ConfirmRestoreHeld(ctx context.Context) error {
	if cause := context.Cause(ctx); errors.Is(cause, ErrRestoreJobTaken) {
		return ErrRestoreJobTaken
	}
	held, ok := ctx.Value(restoreHeldKey{}).(func(context.Context) bool)
	if !ok || held(ctx) {
		return nil
	}
	return ErrRestoreJobTaken
}

// restoreJobKey carries the running job's id.
type restoreJobKey struct{}

// restoreJobOf is the job a restore runs as, empty outside one.
func restoreJobOf(ctx context.Context) string {
	id, _ := ctx.Value(restoreJobKey{}).(string)
	return id
}

// restoreProgressKey carries the running job's phase reporter.
type restoreProgressKey struct{}

// ReportRestoreProgress records the phase a running restore has reached as
// its job's current step. Outside a restore job it does nothing.
func ReportRestoreProgress(ctx context.Context, phase string) {
	if report, ok := ctx.Value(restoreProgressKey{}).(func(string)); ok {
		report(phase)
	}
}

// restoreFailedReason is what a caller reads when a restore failed for a
// reason that is the platform's own; the detail is in the log.
const restoreFailedReason = "the restore did not complete; start it again, and if it fails again ask your platform administrator to check the provisioning log"

// publicRestoreFailures are refusals and outcomes whose own words are meant
// for the user. Anything else wrapped around them stays in the log.
var publicRestoreFailures = []error{
	// A copy's own words come first: its cause may wrap another public error.
	ErrCopyBackupFailed,
	ErrRestoreNotObserved, ErrRestoreTargetDeleting, ErrRestoreTargetInFuture,
	ErrRestoreTargetNotArchived, ErrRestoreTargetNotReached, ErrRestoreBackupUnusable, ErrReplayStalled,
	ErrRestoreTargetNoBackup, ErrRestoreBackupOffHistory,
	ErrRestoreDiskAbovePlan, ErrBackupStorageNotConfigured, ErrNotEnoughCapacity, storagebudget.ErrCountFailed,
	ErrInPlaceRestoreUnsupported, ErrInPlaceNoBackups, ErrProjectOperationRunning,
	ErrCopyNeedsBackups, ErrCopyNoBackupStore, ErrCopyNowUnsupported, ErrCopyNowNeedsRunning,
}

// publicRestoreFailure is the job's failure reason for err.
func publicRestoreFailure(err error) string {
	var inPlace *InPlaceRestoreError
	if errors.As(err, &inPlace) {
		return inPlace.Public
	}
	var limit *OrgProjectLimitError
	if errors.As(err, &limit) {
		return limit.Error()
	}
	if errors.Is(err, ErrNoRoomToRestore) {
		return ErrNoRoomToRestore.Error()
	}
	// A target the backups cannot reach, or whose changes the server cannot
	// replay, says what can be restored instead: its text is written for them.
	var unreachable *RestoreTargetError
	if errors.As(err, &unreachable) {
		return unreachable.Message
	}
	// The refusal of a time carries the times that work.
	var refused *refusedTime
	if errors.As(err, &refused) {
		return refused.Error()
	}
	// A refusal for lack of the platform's room reads as the one sentence; its figures are in the log.
	var exceeded *storagebudget.ExceededError
	if errors.As(err, &exceeded) {
		return exceeded.Error()
	}
	if errors.Is(err, storagebudget.ErrBudgetBusy) {
		return storagebudget.ErrBudgetBusy.Error()
	}
	for _, public := range publicRestoreFailures {
		if errors.Is(err, public) {
			return public.Error()
		}
	}
	return restoreFailedReason
}

// newRestoreJobID is a 16-byte hex token. Collision-resistant enough
// for the restore-job space; doesn't need to be cryptographic.
func newRestoreJobID() string {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		// Fall back to ns timestamp — uniqueness still holds within
		// a single platform process, and the DB has UNIQUE on id.
		return fmt.Sprintf("restore-%d", time.Now().UnixNano())
	}
	return "restore-" + hex.EncodeToString(b)
}

// ErrRestoreJobNotFound is returned by handlers polling on an unknown id.
var ErrRestoreJobNotFound = errors.New("restore job not found")
