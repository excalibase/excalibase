package service

import (
	"context"
	"errors"
	"fmt"
	"log"
	"sync"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/orgguard"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// Named steps of the pause pipeline. They are written onto the project row
// as each one starts, so a pause that stops halfway says where.
const (
	pauseStepStopReplication = "STOP_REPLICATION"
	pauseStepBackup          = "PRE_PAUSE_BACKUP"
	pauseStepStopWorkload    = "STOP_WORKLOAD"
	// pauseStepRestoreReplication is the repair a failed pause runs when it
	// had already stopped the watcher on a database that is still up.
	pauseStepRestoreReplication = "RESTORE_REPLICATION"
	// pauseStepWithdrawEndpoint removes the project's public database
	// endpoint. A paused project must refuse connections rather than
	// publish a port that points at a database which is not running.
	pauseStepWithdrawEndpoint = "WITHDRAW_PUBLIC_ENDPOINT"
	resumeStepStartWorkload   = "START_WORKLOAD"
	resumeStepReplication     = "RESTART_REPLICATION"
	// resumeStepPublishEndpoint brings the endpoint back on the port the
	// project still holds, so a customer's saved connection string works
	// again unchanged.
	resumeStepPublishEndpoint = "PUBLISH_PUBLIC_ENDPOINT"
)

// Backup statuses the adapters report. IN_PROGRESS is neither, so the wait
// keeps going until one of these or the budget runs out.
const (
	backupStatusCompleted = "COMPLETED"
	backupStatusFailed    = "FAILED"
)

// defaultPauseTimeout bounds each observed wait inside a pause: the pre-pause
// backup and the workload stop. A pause of a busy project takes minutes.
const (
	defaultPauseTimeout = 10 * time.Minute
	defaultPausePoll    = 5 * time.Second
)

// PauseService transitions a project ACTIVE → PAUSING → PAUSED, and the
// reverse on Resume. Every stage is observed rather than requested: the
// pre-pause backup must be seen COMPLETED and the workload must be seen
// stopped before the project is recorded PAUSED. A project is never PAUSED
// on the strength of an accepted request.
type PauseService struct {
	returnPlans RestorePlanSource
	instances   storage.InstanceStore
	pausers     map[domain.DeploymentMode]provisioner.Pauser
	// enginePausers serve every engine other than Postgres (ADR 0041); a
	// project's engine picks here first, its deployment mode only for Postgres.
	enginePausers map[domain.DatabaseType]provisioner.Pauser
	backups       PrePauseBackup
	accounts      accountDeletions
	replication   ReplicationRestarter
	poller        provisioner.Poller
	// claimer serialises lifecycle operations per project across replicas.
	// The process-local lock below only orders one project's goroutines in
	// THIS process; the lease is what stops two replicas interleaving.
	claimer ProjectOperationClaimer
	// statusObservers are told every status this service writes, so caches
	// keyed on "is this project's database running" can drop their entries.
	statusObservers []StatusObserver
	// endpoints withdraws and republishes the project's public database
	// endpoint. Nil when the platform offers none.
	endpoints PublicEndpointReconciler
	// runInBackground starts a StartPause or StartResume run; nil uses a goroutine.
	runInBackground func(func())
	// podSlots reads the cluster's pod slots so a resume that would leave the
	// database pods Pending is refused (EXC-747); nil on a single host.
	podSlots PodSlotReader
	// orgGuard refuses to start a project of an organisation whose owner is abuse-suspended (EXC-843); nil allows all.
	orgGuard *orgguard.Guard
	// deletionDropped brings back what a deletion that is given up had taken offline.
	deletionDropped func(context.Context, string)
	standing        StandingAnnouncer // closes the realtime sockets of a paused project (EXC-293)

	// turns orders one project's operations in this process, places bounds how many run at once.
	turns  sync.Map
	places *lifecyclePlaces
	// roomLock lets one resume at a time, of all servers, count the free pod slots and take its own (EXC-1508).
	roomLock func(ctx context.Context, key string) (func(), error)
}

// PrePauseBackup is the slice of BackupService a pause depends on: whether
// the project has anywhere to write a backup, how to start one, and how to
// watch it to completion.
type PrePauseBackup interface {
	// BackupsConfigured reports whether the project has backup storage. A
	// project without it has no backup to take and none to wait for.
	BackupsConfigured(projectID string) (bool, error)
	TriggerManualBackup(ctx context.Context, projectID string) (map[string]interface{}, error)
	// BackupStatus reports one backup's current status.
	BackupStatus(ctx context.Context, projectID, backupID string) (string, error)
	// LatestBackupID names the project's newest backup, so a pause can tell
	// whether the one it recorded is still the recovery point it would take
	// now. Empty means the project has none.
	LatestBackupID(ctx context.Context, projectID string) (string, error)
}

// pauseBackupReuseWindow is how long a pre-pause backup stays the recovery
// point for the episode that took it. A day: long enough that a pause stuck
// on a broken hibernation for hours does not re-dump the database on every
// retry, short enough that a project which has been accepting writes all day
// is not paused behind a stale backup.
const pauseBackupReuseWindow = 24 * time.Hour

// ReplicationRestarter brings the tenant's CDC watcher back after a resume.
// Stopping it is part of the pause (its replication session holds the
// database's shutdown open); restarting it needs the project's credentials,
// which the control plane holds, not the provisioner.
type ReplicationRestarter interface {
	RestartReplication(ctx context.Context, inst *domain.DatabaseInstance) error
}

// PauseServiceConfig wires the dependencies. Instances and Pausers are
// required; Backups, Replication and Poller have working defaults.
type PauseServiceConfig struct {
	Instances storage.InstanceStore
	Pausers   map[domain.DeploymentMode]provisioner.Pauser
	// EnginePausers are the pausers of engines other than Postgres.
	EnginePausers map[domain.DatabaseType]provisioner.Pauser
	Backups       PrePauseBackup
	Replication   ReplicationRestarter
	Poller        provisioner.Poller
	// Claimer must be the SAME claimer the provisioning service holds, or
	// pause and deletion will not exclude one another. Defaults to an
	// in-process claimer, which is correct for a single replica.
	Claimer ProjectOperationClaimer
	// Endpoints reconciles the project's public database endpoint across
	// the pause. Optional: a platform with no public endpoints wires none.
	Endpoints PublicEndpointReconciler
}

// NewPausePoller bounds a pause's observed waits on the wall clock, at the
// package's poll interval.
func NewPausePoller(timeout time.Duration) provisioner.Poller {
	return provisioner.NewPoller(defaultPausePoll, timeout)
}

func NewPauseService(c PauseServiceConfig) *PauseService {
	poller := c.Poller
	if poller.Timeout == 0 {
		poller = provisioner.NewPoller(defaultPausePoll, defaultPauseTimeout)
	}
	claimer := c.Claimer
	if claimer == nil {
		claimer = newInProcessOperationClaimer()
	}
	return &PauseService{
		places:        newLifecyclePlaces(defaultLifecycleConns),
		claimer:       claimer,
		roomLock:      processRoomLock(),
		instances:     c.Instances,
		pausers:       c.Pausers,
		enginePausers: c.EnginePausers,
		backups:       c.Backups,
		replication:   c.Replication,
		poller:        poller,
		endpoints:     c.Endpoints,
	}
}

// pauserFor picks the pauser of the project's engine: Postgres by its
// deployment mode, any other engine by its own. An engine with none is not
// handed to another engine's.
func (s *PauseService) pauserFor(inst *domain.DatabaseInstance) (provisioner.Pauser, bool) {
	if inst.DBType != "" && inst.DBType != domain.PostgreSQL {
		pauser, ok := s.enginePausers[inst.DBType]
		return pauser, ok
	}
	pauser, ok := s.pausers[inst.DeploymentMode]
	return pauser, ok
}

// ErrPauseUnsupported is returned when a project's deployment mode has no
// Pauser registered (the operator owns the DB lifecycle, we don't touch it).
var ErrPauseUnsupported = errors.New("pause not supported for this deployment mode")

// ErrPauseBackupNotCompleted is what a caller is told when the pre-pause
// backup did not finish. The project is left running: pausing a database
// whose backup failed would take away the recovery point it was meant to
// have.
var ErrPauseBackupNotCompleted = errors.New("pause cancelled: the pre-pause backup did not complete; the project is still running")

// ErrPauseNotObserved is what a caller is told when the workload was asked
// to stop but was not seen stopped. The project stays in PAUSING and the
// same call retried converges.
var ErrPauseNotObserved = errors.New("pause did not complete: the project's database was not confirmed stopped; retry to continue")

// ErrResumeNotObserved is what a caller is told when a resume did not reach
// a fully working project. The project stays in RESUMING and a retry
// converges.
var ErrResumeNotObserved = errors.New("resume did not complete: the project was not confirmed running; retry to continue")

// ErrPauseRetrying and ErrResumeRetrying are the same outcomes, worded for a
// platform that retries them itself (EXC-873): the customer is told so instead
// of being asked to retry. They unwrap to the sentinels above.
var (
	ErrPauseRetrying  error = &automaticRetry{ErrPauseNotObserved, "pause did not complete: the project's database was not confirmed stopped; we are retrying automatically"}
	ErrResumeRetrying error = &automaticRetry{ErrResumeNotObserved, "resume did not complete: the project was not confirmed running; we are retrying automatically"}
)

type automaticRetry struct {
	base error
	text string
}

func (e *automaticRetry) Error() string { return e.text }
func (e *automaticRetry) Unwrap() error { return e.base }

// hold takes the project's lifecycle lease for the length of one operation.
// The returned release is safe to defer: it runs on every path out,
// including a panic, so a crashed step cannot leave a project unusable.
//
// A project another operation holds is busy, not broken — the caller is told
// to retry rather than being allowed to interleave with a shutdown that is
// halfway done.
func (s *PauseService) hold(ctx context.Context, projectID string, op ProjectOperation) (func(), error) {
	release, claimed, err := s.claimer.Claim(ctx, projectID, op)
	if err != nil {
		return nil, fmt.Errorf("claim project for %s: %w", op, err)
	}
	if !claimed {
		return nil, fmt.Errorf("%w (%s)", ErrProjectOperationRunning, projectID)
	}
	return release, nil
}

// pausable reports whether a pause has work to do. ACTIVE is the ordinary
// case; PAUSING is a pause that failed part way, and running it again is how
// it converges. Everything else — PAUSED, RESUMING, a teardown, a build — is
// either already there or not a pause's to touch.
func pausable(status string) bool {
	return status == "ACTIVE" || status == string(domain.StatusPausing)
}

// leftToThePass reports, under the lease, an order that is written down and still to be run by InterruptedWork. The
// opposite order is told that the project is busy, as while it runs: a quiet "nothing to do" would be followed by the first.
func leftToThePass(inst *domain.DatabaseInstance) bool { return inst.FailureReason == "" }

// Pause takes the project to PAUSED through observed stages: replication
// stops, the pre-pause backup completes, the workload stops, and only then
// is PAUSED recorded. Idempotent for an already-PAUSED project; a project
// left in PAUSING by a previous attempt is retried from the top.
func (s *PauseService) Pause(ctx context.Context, projectID, reason string) error {
	return s.pause(ctx, projectID, reason, nil)
}

// ErrNoLongerStuck is a stuck retry finding the project settled, or moved on
// to something else, once it held the lease. The retry did nothing: that is a
// project healed, not a failure.
var ErrNoLongerStuck = errors.New("the project is no longer stuck")

// ErrNoLongerIdle is an idle pause finding, once it held the lease, that the
// project is no longer one to pause: seen, resumed or moved off the plan since
// the sweep listed it. The pause did nothing, and that is not a failure.
var ErrNoLongerIdle = errors.New("the project is no longer idle")

// stuckRetry is a retry of a pause or resume the sweep found stuck. It may act
// only while the row still has the status the sweep saw, checked under the
// lease; admitted then runs once, just before the work, to count the attempt.
type stuckRetry struct {
	expect   domain.ProvisioningStage
	admitted func() error
	// moved is what a row with another status answers; ErrNoLongerStuck when nil.
	moved error
}

// newOrder tells an order of its own from a further try of one that is stuck.
func (r *stuckRetry) newOrder() bool { return r == nil || r.expect == domain.StatusActive }

// confirm reads the row under the lease. A nil retry is an ordinary caller.
func (r *stuckRetry) confirm(ctx context.Context, instances storage.InstanceStore, projectID string) error {
	if r == nil {
		return nil
	}
	inst, err := instances.FindByProjectID(projectID)
	if err != nil {
		return storage.ReadFailed(theProject, err)
	}
	if inst == nil {
		return fmt.Errorf("project not found: %s", projectID)
	}
	if inst.Status != string(r.expect) {
		moved := r.moved
		if moved == nil {
			moved = ErrNoLongerStuck
		}
		return fmt.Errorf("%w: %s is %s", moved, projectID, inst.Status)
	}
	return whileHeld(ctx, r.admitted)
}

// PauseStuck finishes a pause the sweep found stuck in PAUSING. It never starts
// a pause of a project that has since been resumed or settled.
func (s *PauseService) PauseStuck(ctx context.Context, projectID, reason string, admitted func() error) error {
	return s.pause(ctx, projectID, reason, &stuckRetry{expect: domain.StatusPausing, admitted: admitted})
}

// PauseIdle pauses a project the idle sweep judged idle, only while the row is
// still ACTIVE under the lease. admitted runs once, just before the work, and
// judges the project again: the sweep may have listed it long before its turn.
func (s *PauseService) PauseIdle(ctx context.Context, projectID, reason string, admitted func() error) error {
	return s.pause(ctx, projectID, reason, &stuckRetry{expect: domain.StatusActive, admitted: admitted, moved: ErrNoLongerIdle})
}

func (s *PauseService) pause(ctx context.Context, projectID, reason string, retry *stuckRetry) error {
	return s.runInTurn(ctx, projectID, retry, func(ctx context.Context) (begunRun, error) {
		return s.beginPause(ctx, projectID, reason, retry, nil)
	})
}

// StartPause admits the pause and records PAUSING as Pause does, then runs
// the rest detached from the request (EXC-473): the backup alone outlasts
// what a browser waits for. It reports false when there is nothing to do.
// The lease is held until the run ends; done, when given, gets its outcome,
// which is also on the project.
func (s *PauseService) StartPause(ctx context.Context, projectID, reason string, done func(error)) (bool, error) {
	return s.startInTurn(ctx, projectID, done, func(ctx context.Context) (begunRun, error) {
		return s.beginPause(ctx, projectID, reason, nil, nil)
	})
}

// beginPause takes the lease, admits the pause and records PAUSING. The
// returned run finishes it and releases the lease; nil means nothing to do.
func (s *PauseService) beginPause(ctx context.Context, projectID, reason string, retry *stuckRetry, stopApps appsStopper) (begunRun, error) {
	ctx = watchLease(ctx)
	op := OperationPause
	if reason == PauseReasonDeletion {
		op = OperationDeletion // the delete's own first step: beside a job on the queue it is let through as the delete is
	}
	release, err := s.hold(ctx, projectID, op)
	if err != nil {
		return nil, err
	}
	// A caller hanging up must not leave the project half paused; the waits bound themselves.
	ctx = context.WithoutCancel(ctx)
	if err := retry.confirm(ctx, s.instances, projectID); err != nil {
		release()
		return nil, err
	}
	run, err := s.admitPause(ctx, projectID, reason, stopApps, retry.newOrder())
	if err != nil || run == nil {
		release()
		return nil, err
	}
	return func(now bool) error {
		defer release()
		if !now {
			return nil
		}
		return run()
	}, nil
}

func (s *PauseService) admitPause(ctx context.Context, projectID, reason string, stopApps appsStopper, newOrder bool) (func() error, error) {
	inst, err := s.instances.FindByProjectID(projectID)
	if err != nil {
		return nil, storage.ReadFailed(theProject, err)
	}
	if inst == nil {
		return nil, fmt.Errorf("project not found: %s", projectID)
	}
	if inst.NoDatabase {
		// Pause and resume stop and start the database; there is none.
		return nil, fmt.Errorf("%w: %s", domain.ErrNoDatabase, projectID)
	}
	pauser, ok := s.pauserFor(inst)
	if !ok {
		return nil, ErrPauseUnsupported
	}
	if domain.IsDeletionStatus(inst.Status) {
		// The one-way door: a teardown owns the project's resources now, so
		// the caller is told rather than quietly ignored.
		return nil, storage.ErrProjectDeleting
	}
	if err := deletionUnderWay(inst, reason); err != nil {
		return nil, err
	}
	if inst.Status == string(domain.StatusResuming) && leftToThePass(inst) {
		return nil, fmt.Errorf(banBusyFormat, ErrProjectOperationRunning, projectID)
	}
	if !pausable(inst.Status) {
		// PAUSED is already there; anything else is a state a pause has no
		// business rewriting. A deletion is recorded on a PAUSED one before its apps stop.
		return nil, s.recordDeletionOnPaused(ctx, inst, stopApps)
	}
	if newOrder {
		clearAttempts(inst)
	}
	again := inst.Status == string(domain.StatusPausing)
	if err := s.enterPausing(ctx, inst, reason, stopApps); err != nil {
		return nil, err
	}
	return func() error { return s.finishAdmittedPause(ctx, pauser, inst, again) }, nil
}

// finishAdmittedPause runs what an admitted pause recorded as PAUSING and writes how it ended.
func (s *PauseService) finishAdmittedPause(ctx context.Context, pauser provisioner.Pauser, inst *domain.DatabaseInstance, again bool) error {
	step, err := s.runPause(ctx, pauser, inst)
	if errors.Is(err, errLeaseLost) || leaseLost(ctx) != nil {
		return errLeaseLost
	}
	if err != nil {
		if step == pauseStepBackup && again && s.mayBeStopped(pauser, inst) {
			return s.failStoppedWithoutBackup(ctx, inst, err)
		}
		return s.failPause(ctx, inst, step, err)
	}
	return s.finishPause(ctx, inst)
}

// SetBackgroundRunner replaces how started pauses and resumes run (tests).
func (s *PauseService) SetBackgroundRunner(run func(func())) { s.runInBackground = run }

// startInBackground runs an admitted operation, then gives its turn and place back.
func (s *PauseService) startInBackground(leave func(), run begunRun, done func(error)) {
	task := func() {
		defer leave()
		err := run(true)
		if err != nil {
			log.Printf("pause service: background operation did not complete: %v", err)
		}
		if done != nil {
			done(err)
		}
	}
	if s.runInBackground != nil {
		s.runInBackground(task)
		return
	}
	go task()
}

// runPause performs the ordered stages, returning the step that failed.
//
// The backup goes first. The watcher does not hold up a backup — only the
// smart shutdown — so stopping replication earlier would buy nothing and
// would leave a running project without CDC for the whole length of a
// backup, which is the step most likely to fail. Replication stops only once
// there is a recovery point and the shutdown is the next thing to happen.
func (s *PauseService) runPause(ctx context.Context, pauser provisioner.Pauser, inst *domain.DatabaseInstance) (string, error) {
	if err := s.takeLastBackup(ctx, inst); err != nil {
		return pauseStepBackup, err
	}
	if err := leaseLost(ctx); err != nil {
		return pauseStepBackup, err
	}
	return s.stopServing(ctx, pauser, inst)
}

func (s *PauseService) stopServing(ctx context.Context, pauser provisioner.Pauser, inst *domain.DatabaseInstance) (string, error) {
	if err := pauser.StopReplication(ctx, inst.Namespace, inst.Infra.ClusterName); err != nil {
		return pauseStepStopReplication, err
	}
	if err := leaseLost(ctx); err != nil {
		return pauseStepStopReplication, err
	}
	err := s.recordStopAsked(ctx, inst)
	if err == nil {
		err = pauser.Pause(ctx, inst.Namespace, inst.Infra.ClusterName)
	}
	if err != nil {
		// The database is still up and its watcher is gone: put replication
		// back before reporting, or the project runs on with its slot
		// retaining WAL that nothing consumes.
		return s.repairReplication(ctx, inst, pauseStepStopWorkload, err)
	}
	if err := leaseLost(ctx); err != nil {
		return pauseStepStopWorkload, err
	}
	// The database is observed stopped, so the endpoint now fronts nothing.
	// It goes last: a pause that failed earlier leaves a running project
	// still reachable on the port its customers have saved.
	if s.endpoints != nil {
		if err := s.endpoints.Withdraw(ctx, inst); err != nil {
			return pauseStepWithdrawEndpoint, err
		}
	}
	return "", nil
}

// repairReplication restarts the watcher a failed pause had already stopped,
// and reports which failure the caller should be told about. The original
// cause wins when the repair succeeds; a repair that itself fails is the
// more serious of the two, because it leaves a running project with
// replication off and that has to be visible and retryable.
func (s *PauseService) repairReplication(ctx context.Context, inst *domain.DatabaseInstance, step string, cause error) (string, error) {
	if s.replication == nil || leaseLost(ctx) != nil {
		return step, cause // without the lease the watcher is for whoever goes on
	}
	if err := s.replication.RestartReplication(ctx, inst); err != nil {
		log.Printf("pause %s: %v; restarting replication also failed: %v", inst.ProjectID, cause, err)
		return pauseStepRestoreReplication, err
	}
	return step, cause
}

// awaitPrePauseBackup starts the pre-pause backup and returns only once it
// is observed COMPLETED. A project with no backup storage takes no backup:
// there is nothing to write and nothing to wait for, which is an explicit
// branch rather than a silently skipped step.
func (s *PauseService) awaitPrePauseBackup(ctx context.Context, inst *domain.DatabaseInstance) error {
	if s.backups == nil {
		return nil
	}
	projectID := inst.ProjectID
	configured, err := s.backups.BackupsConfigured(projectID)
	if err != nil {
		return fmt.Errorf("resolve backup storage: %w", err)
	}
	if !configured {
		log.Printf("pause %s: no backup storage configured; pausing without a pre-pause backup", projectID)
		return nil
	}
	backupID, err := s.episodeBackup(ctx, inst)
	if err != nil {
		return err
	}
	if backupID == "" {
		started, err := s.backups.TriggerManualBackup(ctx, projectID)
		if err != nil {
			return fmt.Errorf("trigger pre-pause backup: %w", err)
		}
		backupID, _ = started["id"].(string)
		if backupID == "" {
			return errors.New("pre-pause backup was accepted without an id; it cannot be followed to completion")
		}
		// Record it before waiting. A wait that times out leaves the backup
		// running, and the retry has to observe THAT one rather than file a
		// second beside it.
		if err := s.rememberEpisodeBackup(ctx, inst, backupID); err != nil {
			return err
		}
	}
	// The backup is "outstanding" until it reports COMPLETED; a FAILED one
	// is not outstanding, it is over, so it ends the wait as an error.
	return s.poller.WaitUntilClear(ctx, "pre-pause backup "+backupID, func(ctx context.Context) ([]string, error) {
		status, err := s.backups.BackupStatus(ctx, projectID, backupID)
		if err != nil {
			return nil, fmt.Errorf("read backup status: %w", err)
		}
		switch status {
		case backupStatusCompleted:
			return nil, nil
		case backupStatusFailed:
			return nil, fmt.Errorf("backup %s reported %s", backupID, status)
		default:
			return []string{status}, nil
		}
	})
}

// failPause leaves a truthful row: still PAUSING, naming the step it stopped
// on and a reason safe to show a caller. The retry starts again from the top
// and converges. A pre-pause backup that did not complete is different — the
// project was never stopped, so it goes back to being a running project.
func (s *PauseService) failPause(ctx context.Context, inst *domain.DatabaseInstance, step string, cause error) error {
	if errors.Is(cause, storage.ErrProjectDeleting) {
		return cause
	}
	clientErr, dropped := pauseRetryingError(inst.PauseReason), false
	switch {
	case step == pauseStepBackup && inst.PauseReason == PauseReasonDeletion && s.lastBackupStillRuns(inst):
		clientErr = errDeletionWaitsForBackup
	case step == pauseStepBackup && inst.PauseReason == PauseReasonDeletion && s.accountIsLeaving(inst.ProjectID):
		clientErr = errDeletionRetriesBackup
	case step == pauseStepBackup:
		clientErr, dropped = backToRunning(inst)
		if dropped {
			clientErr = s.lastBackupFailure(context.Background(), inst.ProjectID)
		}
		clientErr = namingTheEvent(clientErr, cause)
	}
	log.Printf("pause %s stopped at %s: %v", inst.ProjectID, step, cause)
	inst.CurrentStep = step
	inst.FailureReason = clientErr.Error()
	if err := s.persistFrom(ctx, inst, string(domain.StatusPausing)); err != nil {
		return err
	}
	if dropped {
		s.tellDeletionDropped(context.Background(), inst.ProjectID)
	}
	return clientErr
}

func (s *PauseService) markPaused(ctx context.Context, inst *domain.DatabaseInstance) error {
	inst.Status = string(domain.StatusPaused)
	inst.CurrentStep = ""
	inst.FailureReason = ""
	mark := inst.PauseBackupID
	clearPauseRetryBackoff(inst)
	if lacksLastBackup(mark) {
		inst.PauseBackupID = mark
	}
	return s.persistFrom(ctx, inst, string(domain.StatusPausing))
}

// clearPauseRetryBackoff forgets how many attempts it took. The project has
// settled, so the next time it needs pausing it starts from a clean slate
// rather than inheriting a backoff grown by an unrelated failure. It rides
// the ordinary Update, which already refuses a row a teardown owns.
func clearPauseRetryBackoff(inst *domain.DatabaseInstance) {
	clearAttempts(inst)
	// The pause episode is over too: the next one takes its own backup
	// rather than leaning on a recovery point from an old attempt.
	inst.PauseBackupID = ""
	inst.PauseBackupAt = nil
}

// clearAttempts starts the count of tries again. A new order does so in its first write: InterruptedWork takes no
// project that failed three times, and would leave the order of a server that stopped, or found no place, lying.
func clearAttempts(inst *domain.DatabaseInstance) {
	inst.PauseAttempts, inst.PauseLastAttemptAt = 0, nil
}

// Resume takes a PAUSED project back to ACTIVE: the workload starts and is
// waited out by the provisioner, then replication is restarted. Idempotent
// for any project that is not PAUSED.
func (s *PauseService) Resume(ctx context.Context, projectID string) error {
	return s.resume(ctx, projectID, nil)
}

// ResumeStuck finishes a resume the sweep found stuck in RESUMING. It never
// starts the database of a project that has since been paused or settled.
func (s *PauseService) ResumeStuck(ctx context.Context, projectID string, admitted func() error) error {
	return s.resume(ctx, projectID, &stuckRetry{expect: domain.StatusResuming, admitted: admitted})
}

func (s *PauseService) resume(ctx context.Context, projectID string, retry *stuckRetry) error {
	return s.runInTurn(ctx, projectID, retry, func(ctx context.Context) (begunRun, error) {
		return s.beginResume(ctx, projectID, retry, false)
	})
}

// StartResume admits the resume and records RESUMING, then runs the rest
// detached from the request, as StartPause does.
func (s *PauseService) StartResume(ctx context.Context, projectID string, done func(error)) (bool, error) {
	return s.startResume(ctx, projectID, done, false)
}

// SetOrgGuard makes a resume refuse an organisation whose owner is suspended.
func (s *PauseService) SetOrgGuard(guard *orgguard.Guard) { s.orgGuard = guard }

func (s *PauseService) beginResume(ctx context.Context, projectID string, retry *stuckRetry, dropped bool) (begunRun, error) {
	if err := s.orgGuard.CheckProject(ctx, projectID); err != nil {
		return nil, err
	}
	ctx = watchLease(ctx)
	release, err := s.hold(ctx, projectID, resumeOperation(dropped))
	if err != nil {
		return nil, err
	}
	ctx = context.WithoutCancel(ctx)
	if err := retry.confirm(ctx, s.instances, projectID); err != nil {
		release()
		return nil, err
	}
	run, err := s.admitResume(ctx, projectID, dropped, retry.newOrder())
	if err != nil || run == nil {
		release()
		return nil, err
	}
	return func(now bool) error {
		defer release()
		return run(now)
	}, nil
}

func (s *PauseService) admitResume(ctx context.Context, projectID string, dropped, newOrder bool) (begunRun, error) {
	inst, err := s.instances.FindByProjectID(projectID)
	if err != nil {
		return nil, storage.ReadFailed(theProject, err)
	}
	if inst == nil {
		return nil, fmt.Errorf("project not found: %s", projectID)
	}
	if inst.NoDatabase {
		// Pause and resume stop and start the database; there is none.
		return nil, fmt.Errorf("%w: %s", domain.ErrNoDatabase, projectID)
	}
	pauser, ok := s.pauserFor(inst)
	if !ok {
		return nil, ErrPauseUnsupported
	}
	resumable, err := s.resumable(ctx, pauser, inst)
	if err == nil && !resumable && inst.Status == string(domain.StatusPausing) && leftToThePass(inst) {
		return nil, fmt.Errorf(banBusyFormat, ErrProjectOperationRunning, projectID)
	}
	if err != nil || !resumable {
		return nil, err
	}
	placeWritten, err := s.requirePodSlotsToResume(ctx, inst)
	if err != nil {
		return nil, err
	}
	defer placeWritten()

	asked := givenBackIfRefused(*inst, dropped)
	kept := takeDeletionBack(inst)
	if newOrder {
		clearAttempts(inst)
	}
	inst.Status = string(domain.StatusResuming)
	inst.CurrentStep = resumeStepStartWorkload
	inst.FailureReason = ""
	if err := s.persist(ctx, inst); err != nil {
		return nil, err
	}
	return func(now bool) error {
		if !now {
			return nil
		}
		return s.finishAdmittedResume(ctx, pauser, inst, &asked, kept, dropped)
	}, nil
}

// runResume starts the workload and, once the provisioner reports a ready
// primary, brings replication back. Restarting the watcher any earlier would
// point it at a database that is not accepting connections yet.
func (s *PauseService) runResume(ctx context.Context, pauser provisioner.Pauser, inst *domain.DatabaseInstance) (string, error) {
	if err := pauser.Resume(ctx, inst.Namespace, inst.Infra.ClusterName); err != nil {
		return resumeStepStartWorkload, err
	}
	if err := leaseLost(ctx); err != nil {
		return resumeStepStartWorkload, err
	}
	if s.replication != nil {
		if err := s.replication.RestartReplication(ctx, inst); err != nil {
			return resumeStepReplication, err
		}
	}
	// The primary is ready, so the endpoint has something to front again.
	if s.endpoints != nil {
		if _, err := publishUnlessSuspended(ctx, s.endpoints, inst); err != nil {
			return resumeStepPublishEndpoint, err
		}
	}
	return "", nil
}

// persist writes the row unconditionally. Used for the first write of an
// operation, where the precondition was the status this operation just read.
func (s *PauseService) persist(ctx context.Context, inst *domain.DatabaseInstance) error {
	return s.persistFrom(ctx, inst, "")
}

// persistFrom writes the row, pinned to the status this operation last wrote
// when one is given. The lease already stops two operations running at once;
// this is the backstop that makes "PAUSED over a running database" impossible
// even if the lease were bypassed — the write simply matches no row.
//
// The one-way DELETING door and a status that moved underneath are both stop
// signals, returned as they are so the caller can tell them apart.
// StatusObserver is told each time a pause or resume writes a project's
// status. The project-database pool cache uses it to stop holding
// connections on a database the project no longer has running.
type StatusObserver interface {
	ProjectStatusChanged(projectID, status string)
}

// AddStatusObserver registers an observer of lifecycle status writes.
func (s *PauseService) AddStatusObserver(o StatusObserver) {
	s.statusObservers = append(s.statusObservers, o)
}

func (s *PauseService) persistFrom(ctx context.Context, inst *domain.DatabaseInstance, expected string) error {
	inst.UpdatedAt = &domain.FlexTime{Time: time.Now()}
	err := whileHeld(ctx, func() error {
		if expected == "" {
			return s.instances.Update(inst)
		}
		return s.instances.UpdateIfStatus(inst, expected)
	})
	if err != nil {
		if errors.Is(err, errLeaseLost) || errors.Is(err, storage.ErrProjectDeleting) || errors.Is(err, storage.ErrProjectStatusChanged) {
			return err
		}
		return fmt.Errorf("persist %s state for %s: %w", inst.Status, inst.ProjectID, err)
	}
	for _, observer := range s.statusObservers {
		observer.ProjectStatusChanged(inst.ProjectID, inst.Status)
	}
	return nil
}
