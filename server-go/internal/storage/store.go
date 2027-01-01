package storage

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/planbudget"
)

// ErrProjectExists is returned by InstanceStore.Create when the project id is
// already registered. A project id identifies a tenant's database, so a
// collision is always a conflict — never an overwrite of the existing row.
var ErrProjectExists = errors.New("project id already registered")

// ErrDatabaseKeyRetired is returned by Create when the key belonged to a database
// that was deleted: a key is never issued twice. It is also an ErrProjectExists,
// so a caller that only knows a taken id still refuses.
var ErrDatabaseKeyRetired = fmt.Errorf("%w: the key was issued to a database before", ErrProjectExists)

// ErrProjectNotFound is returned by InstanceStore.Update when there is no row
// to update. Update never inserts: a missing row means the caller is working
// from a stale view.
var ErrProjectNotFound = errors.New("project not found")

// ErrProjectDeleting is returned by Update when the stored row is already
// being torn down. Deletion is a one-way door enforced here rather than by
// convention: a caller that read the row before the teardown started would
// otherwise write it back to a usable status — reviving a project whose
// namespace, cluster and credentials are already going away, and wiping the
// record of how far the teardown got. Only the deletion flow's own narrow
// writes may touch such a row.
var ErrProjectDeleting = errors.New("project is being deleted")

// ErrProjectBusy is returned when a deletion is asked for while the project
// is still being built. The build creates resources and credentials the
// teardown would not see, so the two must not overlap.
var ErrProjectBusy = errors.New("project is busy")

// ErrProjectHeldByAccountDeletion refuses the teardown of a project an account deletion holds (EXC-989): a
// cancelled one still bringing it back, which retries until it is, or one whose own grace is still running,
// which a cancel would restore it with. The project's own, earlier grace date does not decide.
var ErrProjectHeldByAccountDeletion = errors.New("project is held by an account deletion")

// StaleBuildAfter is how long a PROVISIONING row keeps counting as a live
// build. The pipeline stamps updated_at on every stage, so a running
// provision never reaches it; a row that has not moved for this long belongs
// to a process that is gone, and must stay deletable. Matches the restore
// orchestrator's staleness window.
const StaleBuildAfter = 30 * time.Minute

// CheckNotBuilding refuses a deletion claim while a build is in flight,
// judging "in flight" by how recently the row moved. A read replica's build is never one: it copies the whole
// database, can run for hours, and keeps its row moving, so the window would make it undeletable; its
// conditional writes stop it and its undo removes what it made.
func CheckNotBuilding(projectID, status string, replica bool, updatedAt, now time.Time) error {
	if !domain.IsBuildingStatus(status) || replica {
		return nil
	}
	if now.Sub(updatedAt) >= StaleBuildAfter {
		// The build stopped moving long ago; its process is gone.
		return nil
	}
	return fmt.Errorf("%w: %s is %s", ErrProjectBusy, projectID, status)
}

// ErrProjectNotDeleting is returned by the deletion flow's narrow writes when
// the row they name is not being torn down. They exist only to move a
// teardown forward, so they must never be a second way into a deletion state.
var ErrProjectNotDeleting = errors.New("project is not being deleted")

// ErrBackupPurgeAlreadyConfirmed is returned when a retried deletion asks to
// keep backups that an earlier attempt was already told to purge. The first
// confirmation stands: the objects may already be partly gone, so silently
// switching to "keep" would report a set of backups that no longer exists.
var ErrBackupPurgeAlreadyConfirmed = errors.New("this deletion was already confirmed to delete the project's backups")

// ErrUnsupportedDeploymentMode is returned when a stored instance row names a
// deployment mode the platform does not operate. The platform hosts the
// databases it provisions, so only k8s and docker are operable; anything else
// must fail loudly rather than be read as a managed instance the platform
// would then try to pause, back up or deprovision.
var ErrUnsupportedDeploymentMode = errors.New("database_instances row has a deployment_mode the platform does not operate")

// CheckDeploymentMode reports whether mode names an operable deployment. An
// empty mode predates the column and reads as k8s.
func CheckDeploymentMode(projectID string, mode domain.DeploymentMode) error {
	switch mode {
	case "", domain.ModeK8s, domain.ModeDocker:
		return nil
	default:
		return fmt.Errorf("%w: project %q is %q", ErrUnsupportedDeploymentMode, projectID, mode)
	}
}

// LeaderLease is one holder's claim on a leader lock. Only its holder can
// release it, and releasing twice does nothing.
type LeaderLease interface {
	Release(ctx context.Context) error
	// Valid reports whether the lease still holds what it was given. A
	// holder whose session died must stop believing it leads.
	Valid(ctx context.Context) bool
}

// LeaderLock guards multi-replica scheduling. Acquire hands back a lease
// when this caller now leads, and (nil, false, nil) when another holder
// already does.
type LeaderLock interface {
	Acquire(ctx context.Context) (LeaderLease, bool, error)
}

// ProjectParametersStore records the tenant Postgres settings a project runs
// with (EXC-492). It is the only write that changes them after creation, and
// like UpdateIfStatus it lands only while the row still holds expected.
type ProjectParametersStore interface {
	UpdateParametersIfStatus(projectID string, parameters map[string]string, expected string) error
}

// ProjectDiskStore records the disk a project's cluster asks for (EXC-492).
// A general Update never changes it; only a resize or a tier change does,
// and only while the row still holds expected.
type ProjectDiskStore interface {
	UpdateStorageSizeIfStatus(projectID, size, expected string) error
}

// ProjectCopiesStore records how many copies a database runs (EXC-952). A general
// Update never changes it. UpdateCopiesIfStatus is the change; FillCopiesIfUnset
// is the one-time fill of a row an older server wrote without it, and writes only
// into a NULL, so it can never overwrite a choice.
type ProjectCopiesStore interface {
	UpdateCopiesIfStatus(projectID string, copies int, expected string) error
	FillCopiesIfUnset(projectID string, copies int) (bool, error)
}

// ProjectBudgetStore admits and records what a database reserves against its
// org's plan budget (EXC-901), before the cluster is changed. Growth the org's
// budget cannot hold is refused with a *planbudget.Refusal; a resize down passes.
type ProjectBudgetStore interface {
	// It returns what the database held before, so a change that fails afterwards can put it back.
	ReserveDatabaseSize(ctx context.Context, projectID string, next planbudget.Reservation) (planbudget.Reservation, error)
	// RestoreDatabaseSize records a previous size again without admitting it: the cluster still runs at it.
	RestoreDatabaseSize(ctx context.Context, projectID string, previous planbudget.Reservation) error
	// BudgetActive says whether the budget admits anything now; off, a size is still recorded but never refused.
	BudgetActive(ctx context.Context) bool
}

// FunctionsRuntimeStore admits a project's functions runtime the first time one
// is needed and records that it exists (EXC-901).
type FunctionsRuntimeStore interface {
	EnsureFunctionsRuntime(ctx context.Context, projectID string) error
}

// ProjectDatabaseStore records a database being added to a project that was
// created without one (EXC-426). The database's create-time choices are fixed
// once it exists, so both writes refuse a project that already has one.
type ProjectDatabaseStore interface {
	// StartDatabaseAdd records, in one write, the row as inst has it (PROVISIONING)
	// with what the new database is created with: DocumentDB, storage class,
	// parameters, disk, copies and the plan room it reserves. from is the status
	// the stored row must still hold: ACTIVE and without a database for an add,
	// FAILED with its database row for a retry (EXC-762), which keeps the
	// project's settings and is admitted on inst.Tier. A FAILED project holds no
	// project slot (EXC-1096) and the one being built does, so with maxProjects
	// above zero a retry is refused with ErrOrgProjectLimitReached while the
	// organisation has none free; zero or less means unlimited.
	// ErrProjectStatusChanged when the row moved, ErrProjectHasDatabase when an
	// add finds a database there.
	StartDatabaseAdd(inst *domain.DatabaseInstance, from string, maxProjects int) error
	// ActivateAddedDatabase is UpdateIfStatus that records, in the same write,
	// that the project now has its database, so no reader sees one without the
	// other (EXC-1166). It is one-way: ErrProjectHasDatabase when the project
	// already has one.
	ActivateAddedDatabase(inst *domain.DatabaseInstance, expected string) error
}

// ErrProjectHasDatabase refuses adding a database to a project that has one.
var ErrProjectHasDatabase = errors.New("project already has a database")

// InstanceStore persists database instance metadata and credentials.
type InstanceStore interface {
	// Create registers a new project. Returns ErrProjectExists when the
	// project id is taken.
	Create(instance *domain.DatabaseInstance) error
	// DatabaseKeyEverIssued reports whether any database ever held key, live or
	// deleted. A read error is returned, never turned into false: an unreadable
	// record must refuse the key.
	DatabaseKeyEverIssued(key string) (bool, error)
	// CreateWithinOrgLimit registers a new project only while its
	// organisation holds fewer than maxProjects slot-holding projects (see
	// HoldsOrgProjectSlot). The count and the insert are one atomic step, so
	// concurrent creates can never both take the last slot. maxProjects of
	// zero or less means unlimited. Returns ErrOrgProjectLimitReached when
	// the organisation is full, and ErrProjectExists for a taken id.
	CreateWithinOrgLimit(instance *domain.DatabaseInstance, maxProjects int) error
	// CountOrgProjects reports how many of the organisation's projects hold
	// one of its tier slots. It answers from the organisation's rows alone,
	// never by loading every instance on the platform.
	CountOrgProjects(orgID string) (int, error)
	// UpdateIfStatusWithinOrgLimit is UpdateIfStatus for a write that moves
	// a project back into a slot-holding status (restoring one in its
	// deletion grace period): it lands only while the organisation has a free
	// slot, counted and written under the same lock CreateWithinOrgLimit
	// takes, so a restore and a create can never both take the last slot.
	// Returns ErrOrgProjectLimitReached when the organisation is full.
	UpdateIfStatusWithinOrgLimit(instance *domain.DatabaseInstance, expected string, maxProjects int) error
	// Update persists changes to an existing project. It never changes the
	// project's id or its owning org, returns ErrProjectNotFound when the
	// row is absent, and ErrProjectDeleting when the stored row is already
	// being torn down — the write is refused outright rather than reviving
	// a project whose resources are going away.
	Update(instance *domain.DatabaseInstance) error
	// BeginDeletion claims the project for teardown: it moves the row into
	// DELETING and records whether the project's backups are to be purged.
	// deleteBackups nil means the caller expressed no preference, which on a
	// retry inherits the decision the first attempt recorded — a bare retry
	// can never drop a purge someone confirmed. It returns the decision now
	// in force, or ErrBackupPurgeAlreadyConfirmed when the caller asks to
	// keep backups an earlier attempt was told to delete.
	BeginDeletion(projectID string, deleteBackups *bool) (bool, error)
	// RecordDeletionFailure stores how far a teardown got on a row that is
	// already being deleted. status lets the backup step leave its own retry
	// marker. It refuses rows that are not being deleted, so it can never be
	// used to push a live project into a deletion state.
	RecordDeletionFailure(projectID string, status domain.ProvisioningStage, step, reason string) error
	// RecordRestoreInterrupted leaves the reason a restore stopped on the
	// target project, without changing its status. It refuses any row that
	// is not RESTORING, so it can never revive a project or disturb one
	// whose restore finished.
	RecordRestoreInterrupted(projectID, step, reason string) error
	// RecordRollbackRetry writes what retrying a failed rollback found, and
	// nothing else, so a retry that took minutes cannot undo what was written
	// meanwhile. It holds to the same rule as UpdateIfStatus.
	RecordRollbackRetry(projectID, rollbackLog, failureReason, expected string) error
	// UpdateIfStatus persists changes only while the stored row still holds
	// expected. It returns ErrProjectStatusChanged when it does not, so an
	// operation whose precondition has gone stops rather than writing over
	// whatever moved the project. Like Update, it refuses a row a teardown
	// owns.
	UpdateIfStatus(instance *domain.DatabaseInstance, expected string) error
	// UpdateRestoreRun is UpdateIfStatus for a RESTORING row that also holds
	// still at step with rollbackLog, which names the run that owns it
	// (EXC-1219): a run that lost its lease writes nothing.
	UpdateRestoreRun(instance *domain.DatabaseInstance, step, rollbackLog string) error
	// RecordPauseAttempt counts a pause that is about to be tried and stamps
	// when, returning the new count. It refuses any project the platform may
	// not serve, so a retry counter can never revive or disturb a row a
	// teardown or a restore owns.
	RecordPauseAttempt(projectID string, at time.Time) (int, error)
	FindByProjectID(projectID string) (*domain.DatabaseInstance, error)
	FindByOwner(ownerID string) ([]*domain.DatabaseInstance, error)
	FindAll() ([]*domain.DatabaseInstance, error)
	Delete(projectID string) error
}

// RetainedBackup names the backups a deleted project left behind and when
// they are purged. It is the only record of them once the project row is gone.
type RetainedBackup struct {
	ProjectID      string
	OrgID          string
	DeploymentMode domain.DeploymentMode
	DeletedAt      time.Time
	PurgeAfter     time.Time
}

// RetainedBackupStore tracks deleted projects' kept backups until the sweep
// purges them.
type RetainedBackupStore interface {
	// RecordRetainedBackups stores the record, replacing any earlier one for
	// the same project.
	RecordRetainedBackups(r RetainedBackup) error
	// DueRetainedBackups lists the records whose purge date is at or before now.
	DueRetainedBackups(now time.Time) ([]RetainedBackup, error)
	DeleteRetainedBackups(projectID string) error
}

// ApplyBeginDeletionIntent builds the explicit form of the backup decision
// passed to BeginDeletion.
func ApplyBeginDeletionIntent(delete bool) *bool { return &delete }

// ApplyBeginDeletion applies the claim rules to an in-memory row so every
// store enforces the same one-way door. It reports the backup decision now in
// force. Callers persist the row afterwards.
func ApplyBeginDeletion(inst *domain.DatabaseInstance, deleteBackups *bool) (bool, error) {
	if err := CheckNotBuilding(inst.ProjectID, inst.Status, inst.IsReadReplica(), lastMoved(inst), time.Now()); err != nil {
		return false, err
	}
	if err := CheckNotProtected(inst.ProjectID, inst.Status, inst.DeletionProtection != nil && *inst.DeletionProtection); err != nil {
		return false, err
	}
	effective := inst.DeletionDeleteBackups
	switch {
	case deleteBackups == nil:
		// No preference: the recorded decision stands.
	case *deleteBackups:
		effective = true
	case inst.DeletionDeleteBackups && domain.IsDeletionStatus(inst.Status):
		return false, fmt.Errorf("%w: %s", ErrBackupPurgeAlreadyConfirmed, inst.ProjectID)
	default:
		effective = false
	}
	inst.DeletionDeleteBackups = effective
	// A teardown begun over one that left no failure: the server at it stopped. Counted, so that a deletion which
	// stops every server is not begun again within the minute for ever.
	if inst.Status == string(domain.StatusDeleting) && inst.DeletionError == "" {
		inst.PauseAttempts++
	} else {
		inst.PauseAttempts = 0
	}
	inst.Status = string(domain.StatusDeleting)
	inst.CurrentStage = domain.StatusDeleting
	inst.DeletionStep = ""
	inst.DeletionError = ""
	inst.DeletionHeldBy = ""
	// The deletion is owed from the claim at the latest, also for a project
	// still in its grace period, so the deletion sweep finishes a teardown that
	// a restart cut short instead of leaving the row in DELETING.
	if now := time.Now().UTC(); inst.DeletionDueAt == nil || inst.DeletionDueAt.After(now) {
		inst.DeletionDueAt = &now
	}
	inst.UpdatedAt = &domain.FlexTime{Time: time.Now()}
	return effective, nil
}

// ApplyDeletionHeldBy applies the DeletionHoldRecorder rule to an in-memory row: only a row still
// PENDING_DELETION is written. Callers persist the row afterwards.
func ApplyDeletionHeldBy(inst *domain.DatabaseInstance, heldBy string) error {
	if inst.Status != string(domain.StatusPendingDeletion) {
		return fmt.Errorf("%w: %s is not scheduled for deletion", ErrProjectStatusChanged, inst.ProjectID)
	}
	inst.DeletionHeldBy = heldBy
	return nil
}

// ApplyDeletionFailure records a stopped teardown on an in-memory row,
// refusing rows no teardown owns.
func ApplyDeletionFailure(inst *domain.DatabaseInstance, status domain.ProvisioningStage, step, reason string) error {
	if !domain.IsDeletionStatus(inst.Status) {
		return fmt.Errorf("%w: %s is %s", ErrProjectNotDeleting, inst.ProjectID, inst.Status)
	}
	inst.Status = string(status)
	inst.CurrentStage = status
	inst.DeletionStep = step
	inst.DeletionError = reason
	if status == domain.StatusBackupsPendingDelete {
		// The retry marker also carries the reason on failure_reason, where
		// the purge-retry endpoint and the project view already read it.
		inst.FailureReason = reason
	}
	inst.UpdatedAt = &domain.FlexTime{Time: time.Now()}
	return nil
}

// ErrRestoreAlreadyRunning refuses a restore that duplicates or conflicts
// with one still running for the same project.
var ErrRestoreAlreadyRunning = errors.New("a restore of this project is already running; wait for it to finish")

// RestoreJobsConflict reports whether a running job and a new one may not run
// together: an in-place restore excludes every other restore of its project,
// and two copies of the same project to the same point are one restore.
func RestoreJobsConflict(running, next *domain.RestoreJob) bool {
	if running.SourceProjectID != next.SourceProjectID {
		return false
	}
	if running.Mode == domain.RestoreModeInPlace || next.Mode == domain.RestoreModeInPlace {
		return true
	}
	return running.TargetKind == next.TargetKind && running.TargetValue == next.TargetValue
}

// ErrProjectNotRestoring is returned when a restore-interrupted marker is
// asked for on a project that is not being restored.
var ErrProjectNotRestoring = errors.New("project is not being restored")

// ApplyRestoreInterrupted stamps the reason a restore stopped onto a target
// project. The status is deliberately untouched: RESTORING is what keeps the
// project from being served, and it is also what makes it deletable.
func ApplyRestoreInterrupted(inst *domain.DatabaseInstance, step, reason string) error {
	if inst.Status != string(domain.StatusRestoring) {
		return fmt.Errorf("%w: %s is %s", ErrProjectNotRestoring, inst.ProjectID, inst.Status)
	}
	inst.CurrentStep = step
	inst.FailureReason = reason
	inst.UpdatedAt = &domain.FlexTime{Time: time.Now()}
	return nil
}

// ErrProjectStatusChanged is returned when a conditional write finds the
// project no longer in the status the operation last wrote. Something else
// moved it, so this operation's next step is no longer safe.
var ErrProjectStatusChanged = errors.New("project status changed under this operation")

// ErrProjectNotPausable is returned when a pause attempt is counted against
// a project the platform may not serve.
var ErrProjectNotPausable = errors.New("project cannot be paused in its current state")

// ApplyPauseAttempt counts an attempt on the row. The status check is the
// one-way door: a project under teardown, or one whose restore has not been
// confirmed, is not something a retry counter may touch.
func ApplyPauseAttempt(inst *domain.DatabaseInstance, at time.Time) error {
	if domain.IsNotServable(inst.Status) {
		return fmt.Errorf("%w: %s is %s", ErrProjectNotPausable, inst.ProjectID, inst.Status)
	}
	inst.PauseAttempts++
	inst.PauseLastAttemptAt = &domain.FlexTime{Time: at}
	inst.UpdatedAt = &domain.FlexTime{Time: at}
	return nil
}

// CheckUpdatable reports whether a general Update may write the stored row.
func CheckUpdatable(stored *domain.DatabaseInstance) error {
	if domain.IsDeletionStatus(stored.Status) {
		return fmt.Errorf("%w: %s", ErrProjectDeleting, stored.ProjectID)
	}
	return nil
}

// ParameterGroupStore persists parameter groups.
type ParameterGroupStore interface {
	Save(pg *domain.ParameterGroup) error
	FindByName(name string) (*domain.ParameterGroup, error)
	FindAll() ([]*domain.ParameterGroup, error)
	Delete(name string) error
}

// MetricsStore persists time-series metrics.
type MetricsStore interface {
	Append(ctx context.Context, m *domain.DatabaseMetrics) error
	GetHistory(ctx context.Context, projectID string, limit int) ([]domain.DatabaseMetrics, error)
}

// AlertStore persists alerts.
type AlertStore interface {
	Save(ctx context.Context, alert *domain.Alert) error
	GetActive(ctx context.Context) ([]domain.Alert, error)
	GetActiveForProject(ctx context.Context, projectID string) ([]domain.Alert, error)
	GetHistory(ctx context.Context, limit int) ([]domain.Alert, error)
}

// MigrationRecordStore persists migration records.
type MigrationRecordStore interface {
	Save(ctx context.Context, record *domain.MigrationRecord) error
	ListByProject(ctx context.Context, projectID string) ([]domain.MigrationRecord, error)
}

// BackupRecordStore persists backup records.
type BackupRecordStore interface {
	Save(ctx context.Context, record *domain.BackupRecord) error
	ListByProject(ctx context.Context, projectID string) ([]domain.BackupRecord, error)
	UpdateStatus(ctx context.Context, id, status string) error
	// DeleteByProject removes every record of a project whose backups are gone.
	DeleteByProject(ctx context.Context, projectID string) error
	// DeleteThrough removes a project's records timed at or before through.
	DeleteThrough(ctx context.Context, projectID string, through time.Time) error
	// DeleteRecords removes the named records of a project.
	DeleteRecords(ctx context.Context, projectID string, ids []string) error
	// InProgressProjects are the projects with a backup still recorded as running.
	InProgressProjects(ctx context.Context) (map[string]bool, error)
}

// BackupScheduleStore persists per-project backup schedules so the
// scheduler can replay them after a platform restart.
type BackupScheduleStore interface {
	UpsertSchedule(ctx context.Context, s *domain.BackupSchedule) error
	ListEnabledSchedules(ctx context.Context) ([]domain.BackupSchedule, error)
	// GetSchedule is the project's schedule, enabled or not; nil (no error) when it has none.
	GetSchedule(ctx context.Context, projectID string) (*domain.BackupSchedule, error)
	DeleteSchedule(ctx context.Context, projectID string) error
}

// ProjectSlot is the organisation slot a restore into a new project takes
// when it is submitted. MaxProjects of zero or less means unlimited; the zero
// value is what an in-place restore, which takes no slot, passes.
type ProjectSlot struct {
	OrgID       string
	MaxProjects int
}

// RestoreJobStore persists the async restore state machine. The
// orchestrator reads/writes through here so a platform restart can
// replay (or fail) jobs that were RUNNING.
type RestoreJobStore interface {
	UpsertRestoreJob(ctx context.Context, j *domain.RestoreJob) error
	// StartRestoreJob records a new RUNNING job unless a running one
	// conflicts with it (ErrRestoreAlreadyRunning): the same source restored
	// to the same point, or any other restore of a project being replaced in
	// place. A restore into a new project also takes slot: it is refused
	// with ErrOrgProjectLimitReached when the organisation has none free, and
	// while it runs it holds one (EXC-639). The checks and the insert are one
	// atomic step.
	StartRestoreJob(ctx context.Context, j *domain.RestoreJob, slot ProjectSlot) error
	// FindRestoreJob resolves a job only within projectID — the project the
	// caller is already bound to. An id alone never resolves.
	FindRestoreJob(ctx context.Context, projectID, id string) (*domain.RestoreJob, error)
	ListRunningRestoreJobs(ctx context.Context) ([]domain.RestoreJob, error)
	// UpdateRunningRestoreJob writes progress or a terminal outcome, but only
	// while the job is still RUNNING and still owned by owner. It reports
	// whether the write landed: false means the job was taken (its owner was
	// judged dead and the job failed) or is already terminal, and the caller
	// must stop driving it rather than write over the recorded outcome.
	UpdateRunningRestoreJob(ctx context.Context, j *domain.RestoreJob, owner string) (bool, error)
	// HeartbeatRestoreJob refreshes the liveness marker of a job this process
	// owns, reporting whether the job is still ours and still running.
	HeartbeatRestoreJob(ctx context.Context, id, owner string) (bool, error)
	// FailAbandonedRestoreJobs fails every RUNNING job that is not owned by
	// owner and whose heartbeat is older than staleAfter, returning the jobs
	// it failed so the caller can also mark their target projects. Jobs a
	// live replica is driving are left alone.
	FailAbandonedRestoreJobs(ctx context.Context, owner string, staleAfter time.Duration, reason string) ([]domain.RestoreJob, error)
}

// AbandonedRestoreJobs is a job store that lets a sweep look at the jobs a silent process left, take one away
// from its owner, and finish it only after what it made is removed (EXC-1036). A store without it fails them
// as FailAbandonedRestoreJobs does.
type AbandonedRestoreJobs interface {
	// FindAbandonedRestoreJobs lists the RUNNING jobs not owned by owner whose heartbeat is older than
	// staleAfter, with the owner and the exact heartbeat stamp each was seen with.
	FindAbandonedRestoreJobs(ctx context.Context, owner string, staleAfter time.Duration) ([]domain.RestoreJob, error)
	// FenceRestoreJob takes the job away from its owner in one conditional write: it lands only while the job
	// is RUNNING, owned by owner and its heartbeat is still the stamp that was seen. The owner's next beat or
	// write is then refused. The job stays RUNNING, owned by fencedBy, so it does not read as finished.
	FenceRestoreJob(ctx context.Context, id, owner, heartbeat, fencedBy string) (bool, error)
	// SettleFencedRestoreJob ends a job the caller fenced, as status (COMPLETED or FAILED) with reason. It
	// lands only while the job is still RUNNING and owned by fencedBy.
	SettleFencedRestoreJob(ctx context.Context, id, fencedBy, status, reason string) (bool, error)
}

// UserStore persists users for auth.
type UserStore interface {
	CreateUser(ctx context.Context, user *domain.User) error
	FindUserByID(ctx context.Context, id string) (*domain.User, error)
	FindUserByUsername(ctx context.Context, username string) (*domain.User, error)
	// FindUserByEmail matches the address ignoring case.
	FindUserByEmail(ctx context.Context, email string) (*domain.User, error)
	FindAllUsers(ctx context.Context) ([]*domain.User, error)
	// HasHumanUser reports whether any account that is not a service principal exists.
	HasHumanUser(ctx context.Context) (bool, error)
	DeleteUser(ctx context.Context, id string) error
	// UpdateUserPassword writes the already-hashed password to the user
	// record by username. Hashing is the caller's responsibility. Like every new
	// password it moves the credential generation on and ends half done sign-ins.
	UpdateUserPassword(ctx context.Context, username, passwordHash string) error
	// ChangeUserPassword is UpdateUserPassword for the account's own request: it
	// writes only while the generation the request read is current, else
	// credgen.ErrStale. It returns the new generation.
	ChangeUserPassword(ctx context.Context, userID, passwordHash string, generation int64) (int64, error)
	// RenewPasswordHash stores a new hash of the same password, only while was is
	// still the stored one, so a password changed meanwhile stays. It ends no
	// session.
	RenewPasswordHash(ctx context.Context, userID, was, renewed string) error
}

// ErrEmailVerificationInvalid is returned when a verification link is unknown,
// already used, expired, or was sent to an address the account no longer has.
var ErrEmailVerificationInvalid = errors.New("verification link is invalid or has expired")

// ErrOAuthStateInvalid is returned when a sign-in state is unknown, spent or expired.
var ErrOAuthStateInvalid = errors.New("sign-in state is invalid or has expired")

// StudioIdentityStore links Google and GitHub accounts to Studio accounts.
type StudioIdentityStore interface {
	SaveOAuthState(ctx context.Context, stateHash string, state domain.OAuthState, expiresAt time.Time) error
	ConsumeOAuthState(ctx context.Context, stateHash string, now time.Time) (*domain.OAuthState, error)
	FindUserByIdentity(ctx context.Context, provider, subject string) (*domain.User, error)
	FindUserByEmail(ctx context.Context, email string) (*domain.User, error)
	LinkStudioIdentity(ctx context.Context, provider, subject, userID, email string) error
	// MarkStudioPasswordless records that the account holds no password anyone knows;
	// UpdateUserPassword removes the mark.
	MarkStudioPasswordless(ctx context.Context, userID string) error
	// DiscardUserPassword stores an unusable hash and that mark in one transaction.
	DiscardUserPassword(ctx context.Context, userID, unusableHash string) error
	// StudioPasswordless reports whether the account carries that mark.
	StudioPasswordless(ctx context.Context, userID string) (bool, error)
}

// ErrUserNotFound is returned when an operation names a user that does not exist.
var ErrUserNotFound = errors.New("user not found")

// ErrOrgHasProjects is returned when an org is deleted while projects still
// belong to it.
var ErrOrgHasProjects = errors.New("organization still has projects")

// ErrOrgMemberNotFound is returned when a membership change names someone who
// is not a member of the organization.
var ErrOrgMemberNotFound = errors.New("not a member of this organization")

// ErrOwnerOnly refuses a change to an owner's membership made by someone who is not an owner.
var ErrOwnerOnly = errors.New("only an owner can change or remove an owner")

// MemberChange names one membership and who is changing it.
type MemberChange struct {
	OrgID   string
	ActorID string
	UserID  string
	// SeenRole is the role the caller saw in the member list, "" when the caller does not say.
	SeenRole string
}

// ErrLastOwner refuses a change that would leave an organization without an owner.
var ErrLastOwner = errors.New("an organization must keep at least one owner")

// ErrProjectMemberExists is returned when the user is already a member of the project.
var ErrProjectMemberExists = errors.New("already a member of this project")

// EmailVerificationStore records Studio email-verification links (hashed) and
// the account's verified state.
type EmailVerificationStore interface {
	CreateEmailVerification(ctx context.Context, userID, email, tokenHash string, expiresAt time.Time) error
	// ConsumeEmailVerification spends a live link and marks its account
	// verified in one transaction, returning the account's id.
	ConsumeEmailVerification(ctx context.Context, tokenHash string, now time.Time) (string, error)
	MarkEmailVerified(ctx context.Context, userID string, now time.Time) error
}

// ErrInvalidSetupToken is returned by SetupTokenStore.CreateFirstAdmin when
// the given hash does not match the currently stored one-time token — wrong
// value, already burned, or none was ever generated.
var ErrInvalidSetupToken = errors.New("invalid or already-used setup token")

// SetupTokenStore backs the one-time first-admin setup token (EXC-451): a
// fresh platform prints a random token once at startup, and the very first
// registration must present it to become platform_admin.
type SetupTokenStore interface {
	// HasPlatformAdmin reports whether any user already holds the
	// platform_admin role.
	HasPlatformAdmin(ctx context.Context) (bool, error)
	// StoreSetupTokenHash replaces any previously stored one-time token hash
	// with tokenHash. Called once at startup, only when HasPlatformAdmin is
	// false.
	StoreSetupTokenHash(ctx context.Context, tokenHash string) error
	// CreateFirstAdmin verifies tokenHash against the stored one-time token
	// and, only on a match, creates user and deletes the token — both in one
	// transaction, so two callers racing with the same valid token can never
	// both succeed. Returns ErrInvalidSetupToken on a mismatch.
	CreateFirstAdmin(ctx context.Context, tokenHash string, user *domain.User) error
}

// TokenStore persists access tokens (PAT pattern).
type TokenStore interface {
	CreateToken(ctx context.Context, token *domain.AccessToken) error
	// CreateSessionToken stores a Studio session token and its listing row in one transaction, so no
	// session exists that the account page cannot show or end (EXC-990).
	CreateSessionToken(ctx context.Context, token *domain.AccessToken, origin domain.StudioSessionOrigin) error
	FindByTokenHash(ctx context.Context, hash string) (*domain.AccessToken, error)
	ListTokensByUser(ctx context.Context, userID string) ([]*domain.AccessToken, error)
	DeleteToken(ctx context.Context, tokenHash string) error
	// UpdateTokenExpiry rewrites expires_at; nil clears it (never expires).
	// Rotation uses it to shorten the old token to its grace window.
	UpdateTokenExpiry(ctx context.Context, tokenHash string, expiresAt *time.Time) error
	// TouchTokenLastUsed records when the token last authenticated a request.
	TouchTokenLastUsed(ctx context.Context, tokenHash string, at time.Time) error
}

// AccessKeyStore is the part of a token store that serves access keys
// (EXC-763). It is separate so a store that only knows legacy tokens still
// satisfies TokenStore; the Postgres store implements both.
type AccessKeyStore interface {
	// FindByAccessKeyID returns the key with that public ID, revoked or not, or nil.
	FindByAccessKeyID(ctx context.Context, keyID string) (*domain.AccessToken, error)
	// RevokeAccessKey marks the key revoked and keeps its row.
	RevokeAccessKey(ctx context.Context, keyID string, at time.Time) error
}

// ErrAccessKeyGone is returned when the key to shorten is unknown or revoked.
var ErrAccessKeyGone = errors.New("access key is gone or revoked")

// ShorteningAccessKeyStore ends an access key sooner. The expiry moves only
// earlier, decided in the store in one step, so a rotation or another shortening
// racing it can never leave the key living longer than any of them asked. It
// returns the key's expiry afterwards and whether this call moved it; a key
// already ending sooner is left alone (changed false).
type ShorteningAccessKeyStore interface {
	ShortenAccessKey(ctx context.Context, keyID string, until time.Time) (expiresAt *time.Time, changed bool, err error)
}

// ErrAccessKeyLimit is returned when a person already holds the most active
// access keys they may.
var ErrAccessKeyLimit = errors.New("access key limit reached")

// CappedAccessKeyStore creates an access key only while its owner holds fewer
// than maxActive active keys, counted and inserted as one step so parallel
// creates cannot all take the last slot. A holder already over the cap keeps
// their keys and only cannot create more.
type CappedAccessKeyStore interface {
	CreateAccessKeyCapped(ctx context.Context, token *domain.AccessToken, maxActive int) error
}

// ErrAccessKeyNotRotatable is returned when the key to rotate is gone, revoked
// or expired.
var ErrAccessKeyNotRotatable = errors.New("access key cannot be rotated")

// ErrAccessKeyEnding is returned when the key to rotate expires within the
// longest grace window, which includes a key already in a grace window.
var ErrAccessKeyEnding = errors.New("access key is about to expire")

// RotatingAccessKeyStore replaces an access key in one step, under the same
// per-owner lock as the capped create. The old key is read again under the
// lock and must still be active. With no grace it is revoked as the new key is
// stored, so the owner's count does not change. With a grace window it stays
// valid until the window ends, and that is allowed only while the owner holds
// at most maxActive keys, so the count never passes maxActive+1. Either both
// the new key is stored and the old one retired, or nothing changes. It returns
// when the old key now ends, nil for no grace.
type RotatingAccessKeyStore interface {
	RotateAccessKey(ctx context.Context, oldKeyID string, fresh *domain.AccessToken, grace time.Duration, maxActive int) (*time.Time, error)
}

// AuditLogStore persists audit entries.
type AuditLogStore interface {
	Log(ctx context.Context, entry *domain.AuditEntry) error
	Query(ctx context.Context, limit int) ([]domain.AuditEntry, error)
}

// OrgStore persists organizations and memberships.
type OrgStore interface {
	CreateOrg(ctx context.Context, org *domain.Org) error
	// CreateOrgWithOwner writes the org and its creator's owner membership in
	// one transaction. A free org is refused with ErrFreeOrgLimitReached once
	// org.OwnerID ever created maxFreeOrgs free orgs, deleted ones included
	// (zero or less: no cap); a taken
	// slug is ErrOrgSlugTaken.
	CreateOrgWithOwner(ctx context.Context, org *domain.Org, maxFreeOrgs int) error
	// EnsurePersonalOrg creates org, owned by org.OwnerID, only when that
	// account never created an org (a deleted one counts), and reports whether it did. Concurrent calls
	// for one account create one org.
	EnsurePersonalOrg(ctx context.Context, org *domain.Org) (bool, error)
	FindOrgByID(ctx context.Context, id string) (*domain.Org, error)
	FindOrgBySlug(ctx context.Context, slug string) (*domain.Org, error)
	FindOrgsByUser(ctx context.Context, userID string) ([]*domain.Org, error)
	FindAllOrgs(ctx context.Context) ([]*domain.Org, error)
	UpdateOrg(ctx context.Context, org *domain.Org) error
	// DeleteOrg removes the org, or returns ErrOrgHasProjects while any
	// project still belongs to it.
	DeleteOrg(ctx context.Context, id string) error

	AddOrgMember(ctx context.Context, m *domain.OrgMember) error
	RemoveOrgMember(ctx context.Context, change MemberChange) error
	UpdateOrgMemberRole(ctx context.Context, change MemberChange, role string) error
	ListOrgMembers(ctx context.Context, orgID string) ([]*domain.OrgMember, error)
	GetOrgMember(ctx context.Context, orgID, userID string) (*domain.OrgMember, error)
	RowlessStore

	AddProjectMember(ctx context.Context, m *domain.ProjectMember) error
	RemoveProjectMember(ctx context.Context, projectID string, change MemberChange) error
	UpdateProjectMemberRole(ctx context.Context, projectID, userID, role, actorID string) error
	ListProjectMembers(ctx context.Context, projectID string) ([]*domain.ProjectMember, error)
	GetProjectMember(ctx context.Context, projectID, userID string) (*domain.ProjectMember, error)

	CreatePendingInvite(ctx context.Context, invite *domain.PendingInvite) error
	// RestorePendingInvite files an invite that was spent by a sign-up that was
	// then rolled back, unless the address has been invited again since.
	RestorePendingInvite(ctx context.Context, invite *domain.PendingInvite) error
	// FindPendingInviteByToken returns the live invite a token hash names, or
	// ErrInviteInvalid when there is none or it has expired.
	FindPendingInviteByToken(ctx context.Context, tokenHash string, now time.Time) (*domain.PendingInvite, error)
	// AcceptPendingInvite spends the invite and adds the user to its org in
	// one transaction, so a token joins exactly one account.
	AcceptPendingInvite(ctx context.Context, tokenHash, userID string, now time.Time) (*domain.PendingInvite, error)
	// DeletePendingInvite removes one invite of the org, or ErrInviteInvalid when the org holds no such invite.
	DeletePendingInvite(ctx context.Context, orgID string, id int64) error
	ListPendingInvites(ctx context.Context, orgID string) ([]*domain.PendingInvite, error)
}

// NatsCredentialStore persists the per-principal NATS bus credentials
// (EXC-324). Only bcrypt
// hashes are kept; the plaintext lives in the principal's k8s Secret.
type NatsCredentialStore interface {
	UpsertNatsCredential(ctx context.Context, principal, projectID, passwordHash string) error
	DeleteNatsCredential(ctx context.Context, principal string) error
	DeleteNatsCredentialsForProject(ctx context.Context, projectID string) error
}

// lastMoved is when the row was last written. A row that has never been
// updated is judged by when it was created.
func lastMoved(inst *domain.DatabaseInstance) time.Time {
	if inst.UpdatedAt != nil {
		return inst.UpdatedAt.Time
	}
	if inst.CreatedAt != nil {
		return inst.CreatedAt.Time
	}
	return time.Time{}
}
