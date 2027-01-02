package service

import (
	"context"
	"errors"
	"fmt"
	"log"
	"runtime/debug"
	"strings"
	"sync"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"

	"github.com/excalibase/provisioning-poc/internal/provisioner"
)

const (
	// RollbackRetryInterval is how often a cleanup that failed is looked at, and
	// the first wait after a retry that failed.
	RollbackRetryInterval = 5 * time.Minute
	// rollbackRetryMaxDelay caps the wait between retries of one project.
	rollbackRetryMaxDelay = time.Hour
	// rollbackRetryAttemptLimit bounds what one attempt waits for under the
	// project's lease, so a stuck removal does not hold off DELETE or an add. The
	// next attempt carries on: every step is idempotent.
	rollbackRetryAttemptLimit = time.Minute
	// rollbackRetryParallelism is how many projects one pass works on at once, so
	// a stuck project does not hold up the rest.
	rollbackRetryParallelism = 4
	// rollbackRetrySlack keeps a retry due on the pass it is meant for, whatever
	// part of the attempt limit the failed attempt used.
	rollbackRetrySlack = 30 * time.Second

	// The failed add's reason says where its backup files stand. The notes are
	// the record the sweep works from, and rows already written carry them.
	purgeWaitingNote  = "; its backup files are removed once its database is"
	purgeFailedNote   = "; its backup files could not be removed, so a retry will be refused"
	purgeNoPurgerNote = "; its backup files were not removed (no backup purger), so a retry will be refused"
)

// The provisioners name these cleanups; a rollback log is matched against them.
func deleteNamespaceCleanup(namespace string) string { return "delete namespace " + namespace }

func removeDatabaseCleanup(namespace string) string {
	return "remove database from namespace " + namespace
}

func removeFailedBuildCleanup(projectID string) string { return "remove failed build " + projectID }

// leftover is what a failed rollback left for the sweep.
type leftover int

const (
	noLeftover leftover = iota
	leftoverNamespace
	leftoverSingleHostBuild
	leftoverAddedDatabase
	leftoverAddBackups
	leftoverRestore
	leftoverRestoreDeletion
	leftoverAddedDatabaseAwaitingDeletion
	leftoverBackupPurge
)

// what names the leftover in an alert to staff.
func (l leftover) what() string {
	if l == leftoverBackupPurge {
		return "backup purge"
	}
	return "rollback cleanup"
}

// errRollbackInProgress is a retry that has nothing to do yet: no failure, so no
// backoff. The next pass looks again.
var errRollbackInProgress = errors.New("the rollback is waiting")

// leftoverOf reads what a row says was left behind. FAILED alone proves nothing,
// since a major upgrade can leave a live project FAILED with its data in the
// namespace, so the sweep touches a row only while it still reports the very
// failure whose rollback fell short, in its own namespace, and is not protected.
func (s *ProvisioningService) leftoverOf(inst *domain.DatabaseInstance) leftover {
	if inst.Status == string(domain.StatusBackupsPendingDelete) {
		return s.purgeLeftoverOf()
	}
	failed := inst.Status == string(domain.StageFailed)
	switch inst.DeploymentMode {
	case domain.ModeDocker:
		if failed && !isProtected(inst) && failedCleanupOf(inst, removeFailedBuildCleanup(inst.ProjectID)) {
			return leftoverSingleHostBuild
		}
	case domain.ModeK8s:
		return s.clusterLeftoverOf(inst)
	}
	return noLeftover
}

// purgeLeftoverOf is a teardown's backup purge that failed after its resources
// were gone. Only the admin purge route retried it until EXC-873, so the sweep
// takes it only while the SelfHeal flag is on.
func (s *ProvisioningService) purgeLeftoverOf() leftover {
	if s.backupPurger == nil {
		return noLeftover
	}
	return leftoverBackupPurge
}

func (s *ProvisioningService) clusterLeftoverOf(inst *domain.DatabaseInstance) leftover {
	if s.k8sClient == nil {
		return noLeftover
	}
	switch {
	case inst.Status == string(domain.StageFailed):
		return failedProjectLeftover(inst)
	case inst.Status == string(domain.StatusDeleting) && isFailedRestore(inst):
		// The sweep's own final delete, stopped part way. Nobody asked for it, so
		// nobody else will retry it.
		return leftoverRestoreDeletion
	case inst.Status == string(domain.StatusActive) && inst.NoDatabase:
		return s.failedAddLeftover(inst)
	case inst.Status == string(domain.StatusPendingDeletion) && inst.NoDatabase && !isProtected(inst) && failedAddRemovalFailed(inst):
		// Only the cluster: what it archived stays for the grace period to decide.
		return leftoverAddedDatabaseAwaitingDeletion
	}
	return noLeftover
}

func failedProjectLeftover(inst *domain.DatabaseInstance) leftover {
	switch {
	case isProtected(inst):
		return noLeftover
	case isFailedRestore(inst):
		return leftoverRestore
	case ownsItsNamespace(inst) && failedCleanupOf(inst, deleteNamespaceCleanup(inst.Namespace)):
		return leftoverNamespace
	}
	return noLeftover
}

func (s *ProvisioningService) failedAddLeftover(inst *domain.DatabaseInstance) leftover {
	if failedAddRemovalFailed(inst) {
		return leftoverAddedDatabase
	}
	if s.backupPurger != nil && (strings.Contains(inst.FailureReason, purgeWaitingNote) ||
		strings.Contains(inst.FailureReason, purgeFailedNote) || strings.Contains(inst.FailureReason, purgeNoPurgerNote)) {
		return leftoverAddBackups
	}
	return noLeftover
}

// failedAddRemovalFailed reports a failed add whose cluster removal fell short.
// Unlike a FAILED row's log this one needs no scope, old rows' logs included: a row
// without a database cannot leave this failure except by a new add, which clears
// the log, and what it licenses is a cluster the row says it doesn't have.
func failedAddRemovalFailed(inst *domain.DatabaseInstance) bool {
	name := removeDatabaseCleanup(inst.Namespace)
	for _, result := range parseRollbackLog(inst.RollbackLog) {
		if result.Name == name && !result.OK {
			return true
		}
	}
	return false
}

// failedAddStillStands reports a failed add whose cluster has not been seen to go.
func failedAddStillStands(inst *domain.DatabaseInstance) bool {
	return failedAddRemovalFailed(inst) ||
		strings.Contains(inst.FailureReason, purgeWaitingNote)
}

// ownsItsNamespace is the name every project's namespace is created under.
func ownsItsNamespace(inst *domain.DatabaseInstance) bool {
	return inst.Namespace == fmt.Sprintf("%s-%s", inst.OrgID, inst.ProjectID)
}

// failedCleanupOf reports the named cleanup failing in the rollback of the failure
// the row still reports. A log kept after the row moved on licenses nothing. The
// failed add's reason can carry notes after the failure, hence the prefix.
func failedCleanupOf(inst *domain.DatabaseInstance, name string) bool {
	for _, result := range parseRollbackLog(inst.RollbackLog) {
		if result.Name == name && !result.OK && result.ForFailure != "" && strings.HasPrefix(inst.FailureReason, result.ForFailure) {
			return true
		}
	}
	return false
}

// isFailedRestore reports the row a restore left when it could not remove its
// copy. Each condition is something only that path writes together.
func isFailedRestore(inst *domain.DatabaseInstance) bool {
	if inst.RestoredFromProjectID == "" || inst.FailureReason != failedRestoreReason || !ownsItsNamespace(inst) {
		return false
	}
	for _, result := range parseRollbackLog(inst.RollbackLog) {
		if result.OK {
			continue
		}
		switch result.Name {
		case restoreNamespaceCleanup(inst.Namespace), restoreClusterCleanup(inst.Namespace), unverifiedRowCleanup:
			return true
		}
	}
	return false
}

// RetryFailedRollbacks finishes the rollbacks a failed cleanup left short and
// answers with the projects it finished. Projects run side by side, each backing
// off on its own while it keeps failing.
func (s *ProvisioningService) RetryFailedRollbacks(ctx context.Context) []string {
	if s.older.mayRemove(ctx) != nil {
		return nil
	}
	s.retryEscalator.tellOpenOrgDeletes(ctx)
	all, err := s.store.FindAll()
	if err != nil {
		log.Printf("ERROR: list projects to retry failed rollbacks: %v", err)
		return nil
	}
	s.alertOpenDeletions(ctx, all) // before the retries, which may take minutes: the list is fresh
	var (
		mu       sync.Mutex
		finished []string
		running  sync.WaitGroup
	)
	slots := make(chan struct{}, rollbackRetryParallelism)
	failing := map[string]bool{}
	for _, inst := range all {
		kind := s.leftoverOf(inst)
		if kind == noLeftover {
			continue
		}
		failing[inst.ProjectID] = true
		if !s.rollbackRetries.due(inst.ProjectID) {
			continue
		}
		projectID := inst.ProjectID
		slots <- struct{}{}
		running.Go(func() {
			defer func() { <-slots }()
			if s.retryProjectRollback(ctx, projectID, kind) {
				mu.Lock()
				defer mu.Unlock()
				finished = append(finished, projectID)
			}
		})
	}
	running.Wait()
	for _, projectID := range finished {
		delete(failing, projectID)
	}
	s.retryEscalator.Reconcile(ctx, RollbackRetryMetricPrefix, failing)
	return finished
}

// retryProjectRollback runs one project's attempt and schedules the next.
func (s *ProvisioningService) retryProjectRollback(ctx context.Context, projectID string, kind leftover) (done bool) {
	defer func() {
		if r := recover(); r != nil {
			log.Printf("ERROR: retry the failed rollback of %s panicked: %v\n%s", projectID, r, debug.Stack())
			s.rollbackRetries.failed(projectID)
			done = false
		}
	}()
	err := s.retryRollback(ctx, projectID)
	switch {
	case err == nil:
		s.rollbackRetries.succeeded(projectID)
		return true
	case errors.Is(err, ErrProjectOperationRunning), errors.Is(err, errRollbackInProgress):
		// Someone else's turn, or nothing to do yet; the next pass looks again.
		return false
	default:
		log.Printf("ERROR: retry the failed rollback of %s: %v", projectID, err)
		attempts := s.rollbackRetries.failed(projectID)
		s.retryEscalator.Failed(ctx, RollbackRetryMetricPrefix, projectID, kind.what(), attempts)
		return false
	}
}

// retryRollback judges the row again under the project's lease, which excludes
// a delete, a pause or a new add that started since the listing.
func (s *ProvisioningService) retryRollback(ctx context.Context, projectID string) error {
	opts := DeprovisionOptions{}
	teardown, err := s.retryUnderLease(ctx, projectID, &opts)
	if err != nil || !teardown {
		return err
	}
	// A delete started while the vault is sealed could only stop at its step and
	// leave the row in DELETING, so it waits for the vault to open.
	if s.vault != nil && s.vault.Sealed() {
		return errRollbackInProgress
	}
	// Takes the lease itself. The copy's namespace, or the backups, have been seen
	// to go, so what is left is the row and the rest of a normal delete.
	return s.finishOwedTeardown(ctx, projectID, opts)
}

// retryUnderLease does what may be done under the lease, and says whether the normal
// delete is owed after it; opts then carries what that delete removes.
func (s *ProvisioningService) retryUnderLease(ctx context.Context, projectID string, opts *DeprovisionOptions) (teardown bool, err error) {
	inst, release, err := s.holdProject(ctx, projectID, OperationRollbackRetry, func(string, string) error { return nil })
	if err != nil {
		return false, err
	}
	defer release()
	attemptCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), s.rollbackRetries.limit())
	defer cancel()
	switch s.leftoverOf(inst) {
	case leftoverNamespace:
		return false, s.retryCleanup(inst, deleteNamespaceCleanup(inst.Namespace), s.k8sClient.DeleteNamespace(attemptCtx, inst.Namespace))
	case leftoverSingleHostBuild:
		return false, s.retrySingleHostBuild(attemptCtx, inst)
	case leftoverAddedDatabase:
		return false, s.retryAddedDatabase(attemptCtx, inst)
	case leftoverAddedDatabaseAwaitingDeletion:
		return false, s.retryCleanup(inst, removeDatabaseCleanup(inst.Namespace), s.removeAddedDatabase(attemptCtx, inst))
	case leftoverAddBackups:
		return false, s.retryAddBackups(attemptCtx, inst, inst.RollbackLog)
	case leftoverRestore:
		return s.retryRestoreNamespace(attemptCtx, inst)
	case leftoverRestoreDeletion:
		return true, nil
	case leftoverBackupPurge:
		opts.DeleteBackups = DeleteBackupsOption(true)
		_, err := s.purgePendingBackups(attemptCtx, inst)
		return err == nil, err
	default:
		return false, nil
	}
}

func (s *ProvisioningService) retryCleanup(inst *domain.DatabaseInstance, name string, err error) error {
	if err != nil {
		return err
	}
	return s.store.RecordRollbackRetry(inst.ProjectID, rollbackLogWithCleanupDone(inst.RollbackLog, name), inst.FailureReason, inst.Status)
}

func (s *ProvisioningService) retrySingleHostBuild(ctx context.Context, inst *domain.DatabaseInstance) error {
	prov, ok := s.factory.Get(inst.DBType)
	if !ok {
		return fmt.Errorf("no provisioner for database type %s", inst.DBType)
	}
	return s.retryCleanup(inst, removeFailedBuildCleanup(inst.ProjectID), prov.Deprovision(ctx, inst.Namespace, inst.ProjectID))
}

func (s *ProvisioningService) removeAddedDatabase(ctx context.Context, inst *domain.DatabaseInstance) error {
	remover, err := s.databaseRemover(inst.DBType)
	if err != nil {
		return err
	}
	return remover.RemoveDatabase(ctx, inst.Namespace, inst.ProjectID)
}

func (s *ProvisioningService) retryAddedDatabase(ctx context.Context, inst *domain.DatabaseInstance) error {
	if err := s.removeAddedDatabase(ctx, inst); err != nil {
		return err
	}
	rollbackLog := rollbackLogWithCleanupDone(inst.RollbackLog, removeDatabaseCleanup(inst.Namespace))
	if strings.Contains(inst.FailureReason, purgeWaitingNote) {
		return s.retryAddBackups(ctx, inst, rollbackLog)
	}
	return s.store.RecordRollbackRetry(inst.ProjectID, rollbackLog, inst.FailureReason, inst.Status)
}

// retryAddBackups purges what the failed add archived, now its cluster is gone.
// Project ids are not reused and a project without a database backs nothing up,
// so everything under its prefix is the failed add's.
func (s *ProvisioningService) retryAddBackups(ctx context.Context, inst *domain.DatabaseInstance, rollbackLog string) error {
	reason := inst.FailureReason
	for _, note := range []string{purgeWaitingNote, purgeFailedNote, purgeNoPurgerNote} {
		reason = strings.ReplaceAll(reason, note, "")
	}
	if s.backupPurger == nil {
		return s.store.RecordRollbackRetry(inst.ProjectID, rollbackLog, reason+purgeNoPurgerNote, inst.Status)
	}
	if err := s.purgeAddedDatabaseBackups(ctx, inst); err != nil {
		if recordErr := s.store.RecordRollbackRetry(inst.ProjectID, rollbackLog, reason+purgeFailedNote, inst.Status); recordErr != nil {
			return errors.Join(err, recordErr)
		}
		return err
	}
	return s.store.RecordRollbackRetry(inst.ProjectID, rollbackLog, reason, inst.Status)
}

// retryRestoreNamespace asks for the copy's namespace to go and reports when it
// has. It never waits under the lease; a namespace still terminating is the next
// attempt's.
func (s *ProvisioningService) retryRestoreNamespace(ctx context.Context, inst *domain.DatabaseInstance) (bool, error) {
	if err := s.k8sClient.DeleteNamespace(ctx, inst.Namespace); err != nil {
		return false, err
	}
	exists, err := s.k8sClient.NamespaceExists(ctx, inst.Namespace)
	if err != nil {
		return false, err
	}
	if exists {
		return false, fmt.Errorf("%w: namespace %s is terminating", errRollbackInProgress, inst.Namespace)
	}
	return true, nil
}

func parseRollbackLog(rollbackLog string) []provisioner.CleanupResult {
	results, err := provisioner.ParseCleanupResults(rollbackLog)
	if err != nil {
		return nil
	}
	return results
}

func rollbackLogWithCleanupDone(rollbackLog, name string) string {
	results := parseRollbackLog(rollbackLog)
	updated := make([]provisioner.CleanupResult, 0, len(results))
	for _, result := range results {
		if result.Name == name {
			// The scope stays: the cleanup finished for the failure it was a rollback for.
			result = provisioner.CleanupResult{Name: name, OK: true, ForFailure: result.ForFailure}
		}
		updated = append(updated, result)
	}
	encoded, err := provisioner.EncodeCleanupResults(updated)
	if err != nil {
		log.Printf("WARN: marshal rollback log: %v", err)
		return rollbackLog
	}
	return encoded
}

// rollbackRetrySchedule keeps each project's next attempt. It lives in the
// process: a new leader starts every project afresh, which only costs one attempt.
type rollbackRetrySchedule struct {
	mu           sync.Mutex
	now          func() time.Time
	attemptLimit time.Duration
	next         map[string]retryBackoff
}

type retryBackoff struct {
	delay    time.Duration
	at       time.Time
	attempts int
}

func (r *rollbackRetrySchedule) clock() time.Time {
	if r.now != nil {
		return r.now()
	}
	return time.Now()
}

func (r *rollbackRetrySchedule) limit() time.Duration {
	if r.attemptLimit > 0 {
		return r.attemptLimit
	}
	return rollbackRetryAttemptLimit
}

func (r *rollbackRetrySchedule) due(projectID string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	entry, waiting := r.next[projectID]
	return !waiting || !r.clock().Before(entry.at)
}

// failed schedules the next attempt and answers how many have failed so far.
// The count lives in the process, like the wait: a new leader starts at one, so
// a restart can only delay an alert, never raise a false one.
func (r *rollbackRetrySchedule) failed(projectID string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.next == nil {
		r.next = map[string]retryBackoff{}
	}
	delay, attempts := RollbackRetryInterval, 1
	if entry, waiting := r.next[projectID]; waiting {
		delay, attempts = min(2*entry.delay, rollbackRetryMaxDelay), entry.attempts+1
	}
	r.next[projectID] = retryBackoff{delay: delay, at: r.clock().Add(delay - r.limit() - rollbackRetrySlack), attempts: attempts}
	return attempts
}

func (r *rollbackRetrySchedule) succeeded(projectID string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.next, projectID)
}

// StartRollbackRetrySweeper retries now and every interval, as leader only. It
// returns the stop.
func (s *ProvisioningService) StartRollbackRetrySweeper(ctx context.Context, leader LeaderChecker, every time.Duration) func() {
	ctx, cancel := context.WithCancel(ctx)
	go func() {
		ticker := time.NewTicker(every)
		defer ticker.Stop()
		for {
			if isLeader(ctx, leader) {
				if finished := s.RetryFailedRollbacks(ctx); len(finished) > 0 {
					log.Printf("finished failed rollbacks: %v", finished)
				}
			}
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
	return cancel
}

// SetRetryEscalator has the sweep alert staff once a project's retries keep
// failing (EXC-873).
func (s *ProvisioningService) SetRetryEscalator(escalator *RetryEscalator) {
	s.retryEscalator = escalator
}

// openDeletionAlertAfter is how long a deletion that began may stay open before staff are told.
const openDeletionAlertAfter = time.Hour

// alertOpenDeletions tells staff of every deletion that began and is not through, in its stop or its removal.
func (s *ProvisioningService) alertOpenDeletions(ctx context.Context, all []*domain.DatabaseInstance) {
	open := map[string]bool{}
	for _, inst := range all {
		since := inst.DeletionDueAt
		if deletionRecorded(inst) {
			since = inst.DeletionScheduledAt
		} else if inst.Status != string(domain.StatusDeleting) {
			continue
		}
		if since != nil && s.deletionClock().Sub(*since) >= openDeletionAlertAfter {
			open[inst.ProjectID] = true // keeps an alert that is open, also during the next try
			if !s.firstTryRuns(inst) {
				s.retryEscalator.DeletionOpen(ctx, inst.ProjectID)
			}
		}
	}
	s.retryEscalator.Reconcile(ctx, openDeletionPrefix, open)
}

// firstTryRuns reports a removal whose try has run for less than one look fits between two sweeps: its due date may be long past,
// because the platform was down or something held it. Every try clears the failed step, so a longer time would hide later tries too.
func (s *ProvisioningService) firstTryRuns(inst *domain.DatabaseInstance) bool {
	return inst.Status == string(domain.StatusDeleting) && inst.DeletionStep == "" && inst.PauseAttempts == 0 &&
		inst.UpdatedAt != nil && s.deletionClock().Sub(inst.UpdatedAt.Time) < DefaultDeletionSweepInterval-RollbackRetryInterval
}
