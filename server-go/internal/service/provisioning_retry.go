package service

import (
	"context"
	"errors"
	"fmt"
	"log"
	"maps"
	"strings"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/metrics"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/storage"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
)

// EXC-762: a project whose database failed to build, and whose rollback was
// seen to finish, builds the database again under its own id, namespace and
// address. The build itself is the add-database pipeline: the row is turned
// into the state that path starts from, and that path runs.

// OperationRetryFailed is the lease a retry of a failed project holds.
const OperationRetryFailed ProjectOperation = "failed project retry"

const (
	// RetryAttemptLimit is how many attempts one project gets in RetryAttemptWindow.
	RetryAttemptLimit  = 3
	RetryAttemptWindow = time.Hour
	// RetryCooldown is the wait after an attempt, the rollback sweep's own interval.
	RetryCooldown = RollbackRetryInterval

	auditRetryRequested    = "retry_requested"
	auditRetryFinished     = "retry_finished"
	retryOutcomeActive     = "active"
	retryOutcomeNoDatabase = "failed_no_database"
	retryOutcomeRefused    = "refused"
)

var (
	// ErrRetryUnavailable is an install that cannot keep the attempt count or the audit.
	ErrRetryUnavailable = errors.New("retrying a failed project is not available on this install")
	// ErrProjectNotFailed refuses a retry of a project that did not fail.
	ErrProjectNotFailed = errors.New("only a failed project can be retried")
	// ErrRetryNotRecoverable is a failed project the platform cannot prove clean:
	// its rollback is unfinished or unrecorded, or it holds data of its own.
	ErrRetryNotRecoverable = errors.New("this project cannot be retried automatically; delete it and create it again, or contact support")
	// ErrRetryWrongMode is a project created in another deployment mode than this install runs.
	ErrRetryWrongMode = errors.New("this project was created in another deployment mode than this install runs, so it cannot be retried here")
	// ErrRetryCleanupPending is the failed attempt's namespace still being removed.
	ErrRetryCleanupPending = errors.New("we are still cleaning up the failed attempt; you can retry in a few minutes")
	// ErrRetryBackupsPending is the failed attempt's backup files not yet cleared.
	ErrRetryBackupsPending = errors.New("the failed attempt's backups could not be cleared yet; try again in a few minutes")
)

// errStoreCannotAddDatabase is a platform store without the writes the add path needs.
var errStoreCannotAddDatabase = errors.New("this platform's store cannot add a database to a project")

// RetryLimitError refuses an attempt that comes too soon or too often, and says when to come back.
type RetryLimitError struct {
	RetryAfter time.Time
	// Wait is the time left to RetryAfter, by the clock that refused the attempt.
	Wait time.Duration
}

func (e *RetryLimitError) Error() string {
	return "too many retries; try again after " + e.RetryAfter.UTC().Format(time.RFC3339)
}

// SetFailedRetry wires the durable attempt count and the audit of retries; without both a retry is refused.
func (s *ProvisioningService) SetFailedRetry(attempts storage.RetryAttemptStore, audit storage.ProjectAuditStore) {
	s.retryAttempts, s.projectAudit = attempts, audit
}

// SetRetryClock replaces the clock the cap and the audit read (tests).
func (s *ProvisioningService) SetRetryClock(now func() time.Time) { s.retryClock = now }

func (s *ProvisioningService) retryNow() time.Time {
	if s.retryClock != nil {
		return s.retryClock()
	}
	return time.Now()
}

// requireFailed admits only a project recorded as FAILED.
func requireFailed(projectID, status string) error {
	if status != string(domain.StageFailed) {
		return fmt.Errorf("project %s is %s: %w", projectID, status, ErrProjectNotFailed)
	}
	return nil
}

// RetryFailedProject builds the failed project's database again and answers
// when the build has ended: with its database, or with the project running
// without one and the failure named.
func (s *ProvisioningService) RetryFailedProject(ctx context.Context, projectID, actorID, ownerPassword string) (*domain.ProvisioningResponse, error) {
	if err := s.orgGuard.CheckProject(ctx, projectID); err != nil {
		return nil, err
	}
	// The caller waits for the answer but does not own the build or its lease.
	ctx = context.WithoutCancel(ctx)
	add, release, err := s.admitRetry(ctx, projectID, actorID, ownerPassword)
	if err != nil {
		return nil, err
	}
	defer release()
	resp, err := add.build(ctx)
	s.auditRetryEnd(ctx, add.inst, actorID, resp)
	return resp, err
}

// RetryFailedProjectInBackground admits the retry as RetryFailedProject does
// and answers once the project is recorded as building (PROVISIONING); the
// build runs on, holding the project's lease until it ends.
func (s *ProvisioningService) RetryFailedProjectInBackground(ctx context.Context, projectID, actorID, ownerPassword string) (*domain.ProvisioningResponse, error) {
	if err := s.orgGuard.CheckProject(ctx, projectID); err != nil {
		return nil, err
	}
	ctx = context.WithoutCancel(ctx)
	add, release, err := s.admitRetry(ctx, projectID, actorID, ownerPassword)
	if err != nil {
		return nil, err
	}
	accepted := projectResponse(add.inst)
	s.startInBackground(func() {
		defer release()
		resp, err := add.build(ctx)
		if err != nil {
			log.Printf("retry of failed project %s did not finish: %v", projectID, err)
		}
		s.auditRetryEnd(ctx, add.inst, actorID, resp)
	})
	return accepted, nil
}

// admitRetry takes the project's lease and admits the retry under it. The
// caller builds, then releases.
func (s *ProvisioningService) admitRetry(ctx context.Context, projectID, actorID, ownerPassword string) (*admittedProject, func(), error) {
	if s.retryAttempts == nil || s.projectAudit == nil {
		return nil, nil, ErrRetryUnavailable
	}
	if _, ok := s.store.(storage.ProjectDatabaseStore); !ok {
		return nil, nil, errStoreCannotAddDatabase
	}
	inst, release, err := s.holdProject(ctx, projectID, OperationRetryFailed, requireFailed)
	if err != nil {
		return nil, nil, err
	}
	add, err := s.startRetry(ctx, inst, actorID, ownerPassword)
	if err != nil {
		release()
		return nil, nil, err
	}
	return add, add.holdUntilRegistered(release), nil
}

// retryRun is what a retry has done to the cluster and the row so far, so a
// failure can put both back.
type retryRun struct {
	inst          *domain.DatabaseInstance
	actorID       string
	namespaceOurs bool
	requested     bool // retry_requested is on the audit trail
}

func (s *ProvisioningService) startRetry(ctx context.Context, inst *domain.DatabaseInstance, actorID, ownerPassword string) (*admittedProject, error) {
	if err := s.vetFailedProject(inst); err != nil {
		return nil, err
	}
	req := retryRequest(inst, ownerPassword)
	copies, err := s.retryCopies(ctx, inst)
	if err != nil {
		return nil, err
	}
	req.Copies = copies
	if err := s.admitRetryRequest(req); err != nil {
		return nil, err
	}
	if err := s.admitRetryAttempt(ctx, inst); err != nil {
		return nil, err
	}
	if inst.DeploymentMode == domain.ModeDocker {
		return s.rebuildSingleHostProject(ctx, inst, actorID, req)
	}
	run := &retryRun{inst: inst, actorID: actorID}
	add, err := s.rebuildProject(ctx, run, req)
	if err != nil {
		s.revertRetry(ctx, run)
		return nil, offerFewerCopies(req, err)
	}
	return add, nil
}

// vetFailedProject refuses what is not a failed create whose rollback is proven complete.
func (s *ProvisioningService) vetFailedProject(inst *domain.DatabaseInstance) error {
	if inst.CurrentStage != domain.StageFailed {
		return fmt.Errorf("project %s is not failed: %w", inst.ProjectID, ErrProjectNotFailed)
	}
	mode := inst.DeploymentMode
	if mode != s.deploymentMode() || (mode == domain.ModeK8s && s.k8sClient == nil) {
		return ErrRetryWrongMode
	}
	if inst.NoDatabase || inst.RestoredFromProjectID != "" || isProtected(inst) || isFailedRestore(inst) {
		return ErrRetryNotRecoverable
	}
	// An interrupted create still being removed: the recovery finishes it, and the retry then works.
	if removalPending(inst, createRemovalCleanup) {
		return ErrRetryCleanupPending
	}
	if mode == domain.ModeDocker {
		return vetRemoval(inst, removeFailedBuildCleanup(inst.ProjectID))
	}
	if !ownsItsNamespace(inst) {
		return ErrRetryNotRecoverable
	}
	return vetRemoval(inst, deleteNamespaceCleanup(inst.Namespace))
}

// vetRemoval admits a proven rollback. One whose only unfinished step is the removal the sweep retries is
// refused as still cleaning up, since it will be admitted once the sweep is through.
func vetRemoval(inst *domain.DatabaseInstance, removal string) error {
	if rollbackProven(inst, removal) {
		return nil
	}
	swept := *inst
	swept.RollbackLog = rollbackLogWithCleanupDone(inst.RollbackLog, removal)
	if failedCleanupOf(inst, removal) && rollbackProven(&swept, removal) {
		return ErrRetryCleanupPending
	}
	return ErrRetryNotRecoverable
}

// rollbackProven reports a rollback whose cleanups all finished, including the
// removal of what the build made (the namespace, or a single host's build), for the very failure the row still reports. Anything less, a
// failed upgrade's row included, proves nothing about what is left behind.
func rollbackProven(inst *domain.DatabaseInstance, removal string) bool {
	results, err := provisioner.ParseCleanupResults(inst.RollbackLog)
	if err != nil || len(results) == 0 {
		return false
	}
	removed := false
	for _, result := range results {
		if !result.OK || result.ForFailure == "" || !strings.HasPrefix(inst.FailureReason, result.ForFailure) {
			return false
		}
		removed = removed || result.Name == removal
	}
	return removed
}

// fewerCopiesInstead is the way a customer has without us when their copies find no room.
const fewerCopiesInstead = " Or add another database to this project: it starts with one copy."

// offerFewerCopies adds that way to a retry of several copies that was refused for room.
func offerFewerCopies(req domain.ProvisioningRequest, err error) error {
	var refusal *RoomRefusal
	if req.Copies == nil || *req.Copies < 2 || !errors.As(err, &refusal) {
		return err
	}
	return &RoomRefusal{asked: refusal.asked, cause: refusal.cause, instead: fewerCopiesInstead}
}

// retryCopies is how many copies the failed database was asked for, as far as the plan allows them now: a plan
// that changed since does not turn a retry into a refusal. Nil when the row records none.
func (s *ProvisioningService) retryCopies(ctx context.Context, inst *domain.DatabaseInstance) (*int, error) {
	if inst.Copies == nil {
		return nil, nil
	}
	tier, err := s.orgTier(ctx, inst.OrgID)
	if err != nil {
		return nil, err
	}
	plan, err := s.tierConfig(ctx, tier)
	if err != nil {
		return nil, err
	}
	copies := min(*inst.Copies, plan.MaxCopies)
	for copies > 1 && !domain.ValidCopies(inst.DBType, copies) {
		copies--
	}
	return &copies, nil
}

// retryRequest is the request the row recorded; a caller cannot widen it. The
// owner login, the tags and the serverless choice are not on the row and take
// their defaults.
func retryRequest(inst *domain.DatabaseInstance, ownerPassword string) domain.ProvisioningRequest {
	req := domain.ProvisioningRequest{
		DBType: inst.DBType, DocumentDB: inst.DocumentDB, StorageClass: inst.StorageClass,
		Parameters: maps.Clone(inst.Parameters), OwnerPassword: ownerPassword, DatabaseName: inst.DatabaseName,
	}
	if inst.DBType == domain.MySQL {
		req.MySQLVersion = inst.MySQLVersion
	} else {
		req.PostgresVersion = inst.PostgresVersion
	}
	if inst.BackupEnabled != nil {
		req.Backup = &domain.BackupSettings{Enabled: *inst.BackupEnabled, Schedule: inst.BackupSchedule, Retention: retentionDays(inst)}
	}
	return req
}

func retentionDays(inst *domain.DatabaseInstance) int {
	if inst.BackupRetentionDays == nil {
		return 0
	}
	return *inst.BackupRetentionDays
}

// admitRetryRequest runs the checks AddDatabase makes before it holds a project.
func (s *ProvisioningService) admitRetryRequest(req domain.ProvisioningRequest) error {
	if err := validateDatabaseRequest(req); err != nil {
		return fmt.Errorf("%w (%v)", ErrDatabaseRequestInvalid, err)
	}
	return s.requireDocumentDBInstalled(req)
}

// admitRetryAttempt refuses the request when it comes too soon or too often. It does not count or audit the attempt:
// that waits until the namespace and backups are ready, so a refusal for cleanup still finishing costs nothing.
func (s *ProvisioningService) admitRetryAttempt(ctx context.Context, inst *domain.DatabaseInstance) error {
	now := s.retryNow()
	attempts, err := s.retryAttempts.RetryAttemptsSince(ctx, inst.ProjectID, now.Add(-RetryAttemptWindow))
	if err != nil {
		return fmt.Errorf("read the retry attempts: %w", err)
	}
	// A refusal by the cap is counted, not audited: the audit table has no
	// retention and a caller repeating the request must not grow it.
	if err := retryLimit(attempts, now); err != nil {
		metrics.FailedRetryCapRefused()
		return err
	}
	return nil
}

// auditRetryRequest records an attempt the cap let through and the cleanup checks passed, so a caller repeating a
// refused request cannot grow the audit table.
func (s *ProvisioningService) auditRetryRequest(ctx context.Context, inst *domain.DatabaseInstance, actorID string) error {
	entry := storage.ProjectAuditEntry{
		ProjectID: inst.ProjectID, OrgID: inst.OrgID, ActorUserID: actorID, Action: auditRetryRequested,
		DetailKind: string(domain.ClassifyFailure(inst.FailureReason)), At: s.retryNow(),
	}
	if err := s.projectAudit.AppendProjectAudit(ctx, entry); err != nil {
		return fmt.Errorf("audit the retry: %w", err)
	}
	return nil
}

// retryLimit answers the refusal the attempts of the last hour call for, newest first.
func retryLimit(attempts []time.Time, now time.Time) error {
	var until time.Time
	if len(attempts) > 0 {
		until = attempts[0].Add(RetryCooldown)
	}
	if len(attempts) >= RetryAttemptLimit {
		if windowEnds := attempts[RetryAttemptLimit-1].Add(RetryAttemptWindow); windowEnds.After(until) {
			until = windowEnds
		}
	}
	if until.After(now) {
		return &RetryLimitError{RetryAfter: until, Wait: until.Sub(now)}
	}
	return nil
}

// rebuildProject makes the namespace again, settles what the failed attempt
// left, records the attempt and starts the database add.
func (s *ProvisioningService) rebuildProject(ctx context.Context, run *retryRun, req domain.ProvisioningRequest) (*admittedProject, error) {
	inst := run.inst
	tier, err := s.orgTier(ctx, inst.OrgID)
	if err != nil {
		return nil, err
	}
	// Before anything is purged: the old cluster may still be terminating and archiving WAL.
	if err := s.requireNamespaceGone(ctx, inst); err != nil {
		return nil, err
	}
	if err := s.clearRetryBackups(ctx, inst); err != nil {
		return nil, err
	}
	ours, err := s.makeRetryNamespace(ctx, inst)
	run.namespaceOurs = ours
	if err != nil {
		return nil, err
	}
	if err := s.retryAttempts.RecordRetryAttempt(ctx, inst.ProjectID, s.retryNow()); err != nil {
		return nil, fmt.Errorf("record the retry attempt: %w", err)
	}
	if err := s.auditRetryRequest(ctx, inst, run.actorID); err != nil {
		return nil, err
	}
	run.requested = true
	// A failed project holds no project slot, so the retry takes one and needs a free one.
	limit, err := s.orgProjectLimit(ctx, tier)
	if err != nil {
		return nil, err
	}
	// The add is admitted on the row as it will be once reopened. Nothing is written until its one write, so a
	// run cut off before that leaves the project FAILED (EXC-1172).
	reopened, err := storage.ApplyReopenFailed(inst, tier)
	if err != nil {
		return nil, err
	}
	add, err := s.startDatabaseAdd(ctx, reopened, req, addStart{from: string(domain.StageFailed), maxProjects: limit})
	if err != nil {
		return nil, s.slotRefusal(err, inst.OrgID, limit, tier)
	}
	return add, nil
}

// requireNamespaceGone refuses while the failed attempt's namespace still exists.
func (s *ProvisioningService) requireNamespaceGone(ctx context.Context, inst *domain.DatabaseInstance) error {
	exists, err := s.k8sClient.NamespaceExists(ctx, inst.Namespace)
	if err != nil {
		return fmt.Errorf("look for the project's namespace: %w", err)
	}
	if exists {
		return ErrRetryCleanupPending
	}
	return nil
}

// makeRetryNamespace creates the project's namespace with its binding, fence
// and quota, and reports whether what exists is the retry's to undo. A namespace
// that is already there, still terminating or made by someone since, is never
// adopted: it would lack all three.
func (s *ProvisioningService) makeRetryNamespace(ctx context.Context, inst *domain.DatabaseInstance) (bool, error) {
	exists, err := s.k8sClient.NamespaceExists(ctx, inst.Namespace)
	if err != nil {
		return false, fmt.Errorf("look for the project's namespace: %w", err)
	}
	if exists {
		return false, ErrRetryCleanupPending
	}
	// Read before anything is written: a failed read made nothing, so there is nothing of ours to undo.
	containerID, err := s.databaseNamespaceContainer(ctx, inst)
	if err != nil {
		return false, err
	}
	// Written before the create: a restart after it must leave a cleanup the sweep finishes.
	if err := s.recordNamespaceCleanup(inst, false, "retry in progress"); err != nil {
		return false, err
	}
	if err := s.createNamespace(ctx, inst, containerID); err != nil {
		if apierrors.IsAlreadyExists(err) {
			s.markNamespaceCleanup(inst, true, "")
			return false, ErrRetryCleanupPending
		}
		// It may have been made and not finished: that is ours to remove.
		return true, fmt.Errorf("create the project's namespace: %w", err)
	}
	return true, nil
}

// clearRetryBackups removes the files the failed create archived: a failed
// create never purged them, and a database is admitted only onto an empty prefix.
func (s *ProvisioningService) clearRetryBackups(ctx context.Context, inst *domain.DatabaseInstance) error {
	if inst.BackupEnabled == nil || !*inst.BackupEnabled {
		return nil
	}
	if s.backupPurger == nil {
		return ErrRetryBackupsPending
	}
	if err := s.purgeAddedDatabaseBackups(ctx, inst); err != nil {
		return ErrRetryBackupsPending
	}
	return nil
}

// revertRetry removes what a retry that did not start had made. The row was not
// written, so the project is still FAILED; a removal that cannot be sent is
// recorded as a failed cleanup for the sweep that finishes rollbacks.
func (s *ProvisioningService) revertRetry(ctx context.Context, run *retryRun) {
	if run.requested {
		s.auditRetryRefused(ctx, run)
	}
	if !run.namespaceOurs {
		return
	}
	cleanupCtx, cancel := provisioner.CleanupContext(ctx)
	defer cancel()
	if err := s.k8sClient.DeleteNamespace(cleanupCtx, run.inst.Namespace); err != nil {
		log.Printf("ERROR: remove the namespace of failed project %s after a retry that did not start: %v", run.inst.ProjectID, err)
		s.markNamespaceCleanup(run.inst, false, err.Error())
		return
	}
	s.markNamespaceCleanup(run.inst, true, "")
}

func (s *ProvisioningService) markNamespaceCleanup(inst *domain.DatabaseInstance, ok bool, cause string) {
	if err := s.recordNamespaceCleanup(inst, ok, cause); err != nil {
		log.Printf("ERROR: record the namespace cleanup of %s: %v", inst.ProjectID, err)
	}
}

func (s *ProvisioningService) recordNamespaceCleanup(inst *domain.DatabaseInstance, ok bool, cause string) error {
	entry := provisioner.CleanupResult{Name: deleteNamespaceCleanup(inst.Namespace), OK: ok, Error: cause, ForFailure: inst.FailureReason}
	results := parseRollbackLog(inst.RollbackLog)
	replaced := false
	for i := range results {
		if results[i].Name == entry.Name {
			results[i], replaced = entry, true
		}
	}
	if !replaced {
		results = append(results, entry)
	}
	encoded, err := provisioner.EncodeCleanupResults(results)
	if err != nil {
		return fmt.Errorf("encode the cleanup log: %w", err)
	}
	return s.store.RecordRollbackRetry(inst.ProjectID, encoded, inst.FailureReason, string(domain.StageFailed))
}

// auditRetryRefused closes the trail of a request that was audited and then never started.
func (s *ProvisioningService) auditRetryRefused(ctx context.Context, run *retryRun) {
	entry := storage.ProjectAuditEntry{
		ProjectID: run.inst.ProjectID, OrgID: run.inst.OrgID, ActorUserID: run.actorID, Action: auditRetryFinished,
		Outcome: retryOutcomeRefused, At: s.retryNow(),
	}
	if err := s.projectAudit.AppendProjectAudit(ctx, entry); err != nil {
		log.Printf("ERROR: audit the refusal of the retry of %s: %v", run.inst.ProjectID, err)
	}
}

// auditRetryEnd records how a build ended: the project has its database, or
// runs without one and the failure is on it.
func (s *ProvisioningService) auditRetryEnd(ctx context.Context, inst *domain.DatabaseInstance, actorID string, resp *domain.ProvisioningResponse) {
	entry := storage.ProjectAuditEntry{
		ProjectID: inst.ProjectID, OrgID: inst.OrgID, ActorUserID: actorID, Action: auditRetryFinished,
		Outcome: retryOutcomeNoDatabase, At: s.retryNow(),
	}
	if resp != nil && resp.Status == string(domain.StatusActive) && !resp.NoDatabase {
		entry.Outcome = retryOutcomeActive
	} else if resp != nil {
		entry.DetailKind = string(domain.ClassifyFailure(resp.FailureReason))
	}
	if err := s.projectAudit.AppendProjectAudit(ctx, entry); err != nil {
		log.Printf("ERROR: audit the end of the retry of %s: %v", inst.ProjectID, err)
	}
}
