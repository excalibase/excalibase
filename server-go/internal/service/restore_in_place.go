package service

import (
	"context"
	"errors"
	"fmt"
	"log"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// OperationRestore holds a project's lifecycle lease while its database is
// replaced from its own backups.
const OperationRestore ProjectOperation = "restore"

var (
	// ErrInPlaceRestoreUnsupported refuses an in-place restore on a
	// deployment whose backups cannot rebuild a project's database.
	ErrInPlaceRestoreUnsupported = errors.New("replacing a project's database from its backups needs a Kubernetes deployment; restore into a new project instead")
	// ErrInPlaceNoBackups refuses an in-place restore of a project with
	// backups off: there is nothing to restore from.
	ErrInPlaceNoBackups = errors.New("this project has no backups to restore from")
	// ErrDatabaseNotReplaced is a replace that stopped before it changed anything.
	ErrDatabaseNotReplaced = errors.New("the database was not replaced")
	// ErrInPlaceRestoreNotConfigured is a platform wired without in-place restores.
	ErrInPlaceRestoreNotConfigured = errors.New("restore: in-place restore is not configured")
)

// The in-place restore's own sentences. Each is a fixed text with at most a
// backup id in it; the customer-facing allowlist is built from them, so a
// change here changes what may be shown.
const (
	RestoreStoppedReason      = "the restore did not complete; restore again from Backups"
	RestoreFirewallDownFormat = "the restore did not complete and the host firewall is still not healthy, so the database could not be put back; once it is healthy, restore backup %s into this project"
	RestoreNotPutBackFormat   = "the restore did not complete and the database could not be put back automatically; its data from just before the restore is in backup %s — restore that backup into this project"
	RestorePutBackFormat      = "the restore did not complete. The database is back as it was when writes were stopped for the restore, at %s (safety backup %s)"
	// RestorePointNotFoundFormat is RestorePutBackFormat where the recovery ran out before the point asked for.
	RestorePointNotFoundFormat = RestorePutBackFormat + ". The point you asked for was not found in the backup that was used"
	RestoreUnfinishedFormat    = "the restore replaced the database but could not be finished, so the result is not confirmed. The data from just before the restore is in backup %s"
	// restoreJobs written before EXC-1219 still hold this sentence.
	RestorePutBackFormatBefore = "the restore did not complete. The database is back to the copy taken at %s (backup %s); anything written after that time may be missing"
	RestoreNotStarted          = "The restore did not start. Nothing was changed."
	RestoreLastWALNotStored    = "The restore did not start, and nothing was changed: the latest changes of this database could not be " +
		"saved to its backups, so replacing it would have lost them. To get data back, restore into a new project " +
		"instead: that works for a moment that is already in the backups."
	RestoreHeldFormat         = "this restore has not succeeded; the data from just before it is in backup %s"
	RestoreUncopied           = "the database could not be copied before replacing it, so nothing was changed; our team has been told"
	RestoreAlsoCopiedFormat   = restoreAlsoCopiedMark + " is in backup %s"
	RestoreKeptFormat         = "the restore did not complete and the restored database could not be copied, so it was kept; the data from just before the restore is in backup %s. Our team has been told"
	RestoreCheckedCopyFormat  = restoreCheckedCopyMark + " are in backup %s"
	RestoreUnverified         = "the restore did not complete and we could not check the database; it may still be there. Our team has been alerted"
	RestoreWritesStillStopped = "the restore did not start and nothing was changed, but the database is not open yet. Opening it is tried again every minute"
)

// restoreCheckedCopyMark starts what a rollback adds about its copy of the database it removed.
const restoreCheckedCopyMark = ". Rows saved while the restored database was being checked"

// restoreAlsoCopiedMark starts what a failed retry adds about its own copy.
const restoreAlsoCopiedMark = ". What the database held before this try"

// InPlaceRestoreError is how an in-place restore that did not complete ends:
// Public is written for the user, Cause stays in the log.
type InPlaceRestoreError struct {
	Public string
	Cause  error
}

func (e *InPlaceRestoreError) Error() string {
	if e.Cause == nil {
		return e.Public
	}
	return e.Public + ": " + e.Cause.Error()
}

func (e *InPlaceRestoreError) Unwrap() error { return e.Cause }

// InPlaceCluster is the deployment's half of an in-place restore.
type InPlaceCluster interface {
	// InPlaceRecoveryTarget resolves req against the project's own backups
	// and refuses a point they cannot reach, before anything changes.
	InPlaceRecoveryTarget(ctx context.Context, inst *domain.DatabaseInstance, req domain.RestoreRequest) (map[string]interface{}, error)
	// TakeSafetyBackup backs the running database up and returns the
	// backup once it has completed.
	TakeSafetyBackup(ctx context.Context, inst *domain.DatabaseInstance) (string, error)
	// ReplaceDatabase swaps the project's database for one recovered to
	// target under the same name, certificates and credentials, returning
	// once it is up.
	ReplaceDatabase(ctx context.Context, inst *domain.DatabaseInstance, target map[string]interface{}) error
	// AdmitCustomers opens a database ReplaceDatabase left shut to customers, once its logins match the
	// records (EXC-1293). A run that ends before that leaves it shut, and the next restore rebuilds it.
	AdmitCustomers(ctx context.Context, inst *domain.DatabaseInstance) error
	DatabaseWriteStopper
}

// DatabaseIdentifier tells a project's database apart from one rebuilt under
// its name, so a rollback never deletes a database nothing replaced.
type DatabaseIdentifier interface {
	// DatabaseIdentity names the database in the cluster. found is false only
	// when the cluster answers that there is none, or that it is going.
	DatabaseIdentity(ctx context.Context, inst *domain.DatabaseInstance) (id string, found bool, err error)
}

// DatabaseReviver is a cluster where a database's data can outlive what
// serves it. It is started again before anything else, so that it is copied
// before a restore replaces it; an error starts nothing.
type DatabaseReviver interface {
	ReviveDatabase(ctx context.Context, inst *domain.DatabaseInstance) error
}

// HostFirewallWaiter is a cluster whose database starts only behind a host
// firewall: a rollback waits for it rather than fail while it is down.
type HostFirewallWaiter interface {
	WaitHostFirewall(ctx context.Context) error
}

// InPlaceProjects is what an in-place restore needs from the project.
type InPlaceProjects interface {
	// HoldForInPlaceRestore takes the project's lifecycle lease and admits
	// a project that is running, or one an earlier restore left stopped.
	HoldForInPlaceRestore(ctx context.Context, projectID string) (*domain.DatabaseInstance, func(), error)
	// Claim tries the project's lifecycle lease once, for a run that may
	// have lost the one it held.
	Claim(ctx context.Context, projectID string, op ProjectOperation) (func(), bool, error)
	StopReplication(ctx context.Context, inst *domain.DatabaseInstance) error
	RestartReplication(ctx context.Context, inst *domain.DatabaseInstance) error
	// ReapplyAccess puts the filed passwords and the revoked API keys back
	// on the recovered database: the backup carries those of its own time.
	ReapplyAccess(ctx context.Context, inst *domain.DatabaseInstance) error
	// EndAppSignIns ends the sessions, one-time links and codes of the project's
	// app users: the backup brings back those of its own time. API keys stay.
	EndAppSignIns(ctx context.Context, inst *domain.DatabaseInstance) error
	// AnnounceDatabaseReplaced tells the data plane to drop what it cached
	// about the project's tables: they are now the backup's.
	AnnounceDatabaseReplaced(ctx context.Context, projectID string)
}

// RestoreAlerter tells staff about a restore that left a database nobody
// could check, and that a later restore closed it.
type RestoreAlerter interface {
	DatabaseUnverified(ctx context.Context, projectID string)
	// DatabaseUncopiable tells staff that every further try is refused until
	// someone acts on the database that is there.
	DatabaseUncopiable(ctx context.Context, projectID string)
	// DatabaseUnopened tells staff that a database is still closed to its
	// customer after a restore that replaced nothing.
	DatabaseUnopened(ctx context.Context, projectID string)
	DatabaseVerified(ctx context.Context, projectID string)
	// CaptureDown tells staff that a restored project's change capture still
	// does not start.
	CaptureDown(ctx context.Context, projectID string)
	// CaptureRunning closes that alert for every project not in down.
	CaptureRunning(ctx context.Context, down map[string]bool)
}

// InPlaceRestore replaces a project's database with its own backups at a
// chosen point. The project keeps its id, slot, endpoints and credentials,
// so a plan at its project limit can restore. The running database is backed
// up first; a replace that cannot be proved is rolled back to that backup.
type InPlaceRestore struct {
	// after spaces the tries of the closing write; tests replace it.
	after     func(time.Duration) <-chan time.Time
	projects  InPlaceProjects
	instances storage.InstanceStore
	probe     DatabaseProbe
	observers []StatusObserver
	alerter   RestoreAlerter
	// newBackups are the first backups of rebuilt databases that still run.
	newBackups sync.WaitGroup
}

// InPlaceRestoreConfig wires an InPlaceRestore. Every field is required
// except Observers and Alerter.
type InPlaceRestoreConfig struct {
	Projects  InPlaceProjects
	Instances storage.InstanceStore
	Probe     DatabaseProbe
	// Observers are told each status the project is given, so pools holding
	// connections to the old database drop them.
	Observers []StatusObserver
	Alerter   RestoreAlerter
}

func NewInPlaceRestore(c InPlaceRestoreConfig) *InPlaceRestore {
	return &InPlaceRestore{projects: c.Projects, instances: c.Instances, probe: c.Probe, observers: c.Observers, alerter: c.Alerter, after: time.After}
}

// Restore replaces projectID's database with cluster, reporting its phases.
func (r *InPlaceRestore) Restore(ctx context.Context, cluster InPlaceCluster, projectID string, req domain.RestoreRequest) error {
	inst, release, err := r.projects.HoldForInPlaceRestore(ctx, projectID)
	if err != nil {
		return err
	}
	defer release()
	if !backupsOn(inst) {
		return ErrInPlaceNoBackups
	}
	target, err := cluster.InPlaceRecoveryTarget(ctx, inst, req)
	if err != nil {
		return err
	}
	way := namedWayBack(inst)
	err = r.run(ctx, cluster, inst, target)
	r.backUpReplaced(ctx, cluster, projectID)
	// The answer names what the project page names by now.
	if row, rerr := r.projectRow(projectID); way != "" && rerr == nil && namedWayBack(row) != "" && namedWayBack(row) != way {
		return stillNaming(err, namedWayBack(row))
	}
	// This try added nothing to it, so it is said of the earlier one.
	return stillNaming(err, ofAnEarlierRestore(way))
}

// rowBackupPattern finds the backups a project's sentence names.
var rowBackupPattern = regexp.MustCompile(`(?:in|restore) backup ([A-Za-z0-9._:-]+)`)

// firstNamedBackup is the first backup reason names, or "".
func firstNamedBackup(reason string) string {
	named := rowBackupPattern.FindStringSubmatch(reason)
	if named == nil {
		return ""
	}
	return strings.TrimSuffix(named[1], ".")
}

// namedWayBack is the stopped project's sentence naming the backup that holds
// its data, or "". It stays on the row until a restore has succeeded.
func namedWayBack(inst *domain.DatabaseInstance) string {
	if inst.Status == string(domain.StatusActive) || firstNamedBackup(inst.FailureReason) == "" {
		return ""
	}
	return inst.FailureReason
}

// holding is the project's sentence once the copy of this try exists: the
// first good copy, and at most this newer one beside it.
func holding(inst *domain.DatabaseInstance, copied string) string {
	if inst.Status == string(domain.StatusActive) {
		return fmt.Sprintf(RestoreHeldFormat, copied)
	}
	before, earlier, _ := strings.Cut(inst.FailureReason, restoreAlsoCopiedMark)
	if first := firstNamedBackup(earlier); first != "" && firstNamedBackup(before) == "" {
		before = fmt.Sprintf(RestoreHeldFormat, first)
	}
	if before == "" {
		before = RestoreStoppedReason
	}
	return before + fmt.Sprintf(RestoreAlsoCopiedFormat, copied)
}

// namesAll reports that text holds every backup way names.
func namesAll(text, way string) bool {
	for _, named := range rowBackupPattern.FindAllStringSubmatch(way, -1) {
		if !strings.Contains(text, strings.TrimSuffix(named[1], ".")) {
			return false
		}
	}
	return true
}

// stillNaming adds the way back to an answer that does not name it already.
func stillNaming(err error, way string) error {
	var outcome *InPlaceRestoreError
	if way == "" || !errors.As(err, &outcome) || namesAll(outcome.Public, way) {
		return err
	}
	return &InPlaceRestoreError{Public: strings.TrimSuffix(outcome.Public, ".") + ". " + way, Cause: outcome.Cause}
}

// run is the restore itself, under the lease, with a target the backups reach.
func (r *InPlaceRestore) run(ctx context.Context, cluster InPlaceCluster, inst *domain.DatabaseInstance, target map[string]interface{}) error {
	before, err := r.databaseToReplace(ctx, cluster, inst)
	if err != nil {
		return err
	}
	running := !before.nothingToKeep() && inst.Status == string(domain.StatusActive)
	release := func() error { return nil }
	// A database that is there is closed before its copy, so that no row lands
	// between the copy and the replace, a stopped project's included (EXC-1286).
	var unanswered error
	if !before.nothingToKeep() {
		// On record before anything is closed, a running project out of service.
		if err := r.closeProject(inst, running); err != nil {
			r.returnUntouched(ctx, inst)
			return err
		}
		release, err = r.holdWrites(ctx, cluster, inst)
		defer func() { _ = release() }()
		if !running && errors.Is(err, ErrNothingClosed) {
			// The copy settles whether it runs: one that fails says so.
			unanswered, err = err, nil
		}
		if err != nil {
			log.Printf(restoreLogLine, inst.ProjectID, err)
			// A stopped project has no other way on: staff are told.
			refusal := r.refuseUncopied(ctx, inst, &InPlaceRestoreError{Public: RestoreNotStarted, Cause: err})
			return r.leaveAsItWas(ctx, inst, refusal, running, release)
		}
	}
	var rollback *safetyBackup
	// With no database left, or none that ever opened, there is nothing to back up or to roll back to.
	if !before.nothingToKeep() {
		if rollback, err = r.safetyPoint(ctx, cluster, inst); err != nil {
			// Whatever is there may hold rows applications wrote, whoever built
			// it: one that cannot be copied is never replaced (EXC-1228).
			return r.leaveAsItWas(ctx, inst, r.refuseUncopied(ctx, inst, err), running, release)
		}
		if unanswered != nil {
			// It was copied, so it runs, and it was copied open.
			log.Printf(restoreLogLine, inst.ProjectID, unanswered)
			r.keepCopyName(inst.ProjectID, rollback)
			return &InPlaceRestoreError{Public: RestoreNotStarted, Cause: unanswered}
		}
	}

	// The copy is named on the row before anything is replaced, so that no
	// end, a restart among them, leaves it unnamed.
	held := namedWayBack(inst)
	if rollback != nil {
		held = holding(inst, rollback.id)
	}
	err = r.toReplacing(inst, running, held, rollback)
	if errors.Is(err, errRunLost) {
		log.Printf(restoreLogLine, inst.ProjectID, err)
		return &InPlaceRestoreError{Public: RestoreNotStarted, Cause: err}
	}
	if err != nil {
		if release() != nil && running {
			return r.stopClosed(ctx, inst, err)
		}
		r.returnUntouched(ctx, inst)
		return err
	}
	ReportRestoreProgress(ctx, domain.RestoreStepReplacing)
	// With no safety backup there was nothing to keep.
	replacing := ctx
	if rollback == nil {
		replacing = withExpendableLastWAL(ctx)
	}
	cause := r.replace(replacing, cluster, inst, target, false)
	// Read after the replace, which records where the database stands now; the
	// row's sentence is from here the one that names this try's copy.
	row := *inst
	row.FailureReason = held
	if cause == nil || errors.Is(cause, errCaptureNotRestarted) {
		return r.finishedRepairingCapture(ctx, &row, rollback, cause)
	}
	if errors.Is(cause, errRunLost) {
		log.Printf(restoreLogLine, inst.ProjectID, cause)
		return &InPlaceRestoreError{Public: RestoreNotStarted, Cause: cause}
	}
	log.Printf(restoreLogLine, inst.ProjectID, cause)
	// What follows a failure does not stop with whoever asked.
	ctx = context.WithoutCancel(ctx)
	if errors.Is(cause, ErrDatabaseUnverified) {
		return r.stopUnverified(ctx, &row, cause)
	}
	if rollback != nil && errors.Is(cause, ErrDatabaseNotReplaced) {
		return r.resumeUnchanged(ctx, &row, cause, release)
	}
	return r.rollBack(ctx, cluster, &row, rollback, before, cause, release)
}

// databaseToReplace is the database as it stands, started where it has to be.
func (r *InPlaceRestore) databaseToReplace(ctx context.Context, cluster InPlaceCluster, inst *domain.DatabaseInstance) (databaseState, error) {
	before, err := databaseBefore(ctx, cluster, inst)
	if err != nil {
		return before, r.refuseUncopied(ctx, inst, &InPlaceRestoreError{Public: refusalWords(err, RestoreNotStarted), Cause: err})
	}
	return before, nil
}

// refuseUncopied is a restore that stops because the database that is there
// cannot be copied. A stopped project has no other way on, so staff are told
// and the customer reads that they were.
func (r *InPlaceRestore) refuseUncopied(ctx context.Context, inst *domain.DatabaseInstance, err error) error {
	var outcome *InPlaceRestoreError
	if inst.Status == string(domain.StatusActive) || !errors.As(err, &outcome) {
		return err
	}
	log.Printf("ERROR: in-place restore %s: the database cannot be copied, nothing was replaced: %v", inst.ProjectID, outcome.Cause)
	// Want of backup room keeps its own words: freeing room is the way on.
	if _, noRoom := backupRoomWords(outcome.Cause); noRoom {
		return outcome
	}
	if r.alerter != nil {
		r.alerter.DatabaseUncopiable(ctx, inst.ProjectID)
	}
	r.dropRestoreOrder(inst)
	return &InPlaceRestoreError{Public: refusalWords(outcome.Cause, RestoreUncopied), Cause: outcome.Cause}
}

// finished closes a restore that replaced the database.
func (r *InPlaceRestore) finished(ctx context.Context, inst *domain.DatabaseInstance, safety *safetyBackup) error {
	if r.alerter != nil {
		r.alerter.DatabaseVerified(ctx, inst.ProjectID)
	}
	run := stopOwner(inst.RollbackLog)
	if run == "" {
		return r.closeAs(inst.ProjectID, domain.StatusActive, "", "")
	}
	ctx = context.WithoutCancel(ctx)
	tried := false
	err := r.retried(inst.ProjectID, func() error { return r.tryCloseRun(ctx, inst, run, &tried) })
	if errors.Is(err, errRunLost) {
		return unfinished(safety, err)
	}
	return err
}

// unfinished is the answer of a run that lost its project after it had
// replaced the database.
func unfinished(safety *safetyBackup, cause error) error {
	public := RestoreUnverified
	if safety != nil {
		public = fmt.Sprintf(RestoreUnfinishedFormat, safety.id)
	}
	return &InPlaceRestoreError{Public: public, Cause: cause}
}

// leaseTryLimit bounds the one try for the lease before the last write.
const leaseTryLimit = 10 * time.Second

// tryCloseRun marks the project running only while its row is as this run
// left it. A dropped lease, a switchover of the platform database among its
// causes, lets the recovery pass mark the row stopped under a restore that
// then succeeds: that mark is taken back, under a lease taken again. tried
// records that a write was sent, whose answer may have been lost.
func (r *InPlaceRestore) tryCloseRun(ctx context.Context, inst *domain.DatabaseInstance, run string, tried *bool) error {
	claimCtx, cancel := context.WithTimeout(ctx, leaseTryLimit)
	defer cancel()
	release, claimed, err := r.projects.Claim(claimCtx, inst.ProjectID, OperationRestore)
	if err != nil {
		return fmt.Errorf("take the lease of %s again: %w", inst.ProjectID, err)
	}
	if claimed {
		defer release()
	}
	row, err := r.projectRow(inst.ProjectID)
	if err != nil {
		return err
	}
	owner := stopOwner(row.RollbackLog)
	if *tried && row.Status == string(domain.StatusActive) {
		return r.recorded(inst.ProjectID, domain.StatusActive, nil)
	}
	// The recovery pass takes the stop's record away, never another one in its place.
	// The pass may also have added what it says of later rows (EXC-1286).
	ours := (owner == run || claimed && owner == "") &&
		(row.FailureReason == inst.FailureReason || claimed && row.FailureReason == withLaterRows(inst.FailureReason))
	step := row.CurrentStep == domain.RestoreStepReplacing || claimed && row.CurrentStep == domain.RestoreStepRestoreStopped
	if !ours || !step || row.Status != string(domain.StatusRestoring) {
		return errors.Join(errRunLost, storage.ErrProjectStatusChanged)
	}
	from := row.CurrentStep
	row.Status, row.CurrentStep, row.FailureReason = string(domain.StatusActive), "", ""
	*tried = true
	err = r.instances.UpdateRestoreRun(row, from, row.RollbackLog)
	if errors.Is(err, storage.ErrProjectStatusChanged) {
		return errors.Join(errRunLost, err)
	}
	return r.recorded(inst.ProjectID, domain.StatusActive, err)
}

// stopUnverified leaves stopped a project whose database could not be read,
// promising nothing about it and advising nothing that would overwrite it.
func (r *InPlaceRestore) stopUnverified(ctx context.Context, inst *domain.DatabaseInstance, cause error) error {
	log.Printf("ERROR: in-place restore %s left the database unchecked: %v", inst.ProjectID, cause)
	if r.alerter != nil {
		r.alerter.DatabaseUnverified(ctx, inst.ProjectID)
	}
	held := inst.FailureReason
	if firstNamedBackup(held) == "" {
		return r.stop(inst, RestoreUnverified, cause)
	}
	// The row goes on naming the copies; the answer says both.
	_ = r.stop(inst, held, cause)
	return &InPlaceRestoreError{Public: RestoreUnverified + ". " + held, Cause: cause}
}

// returnUntouched covers a first write that landed with only its answer lost:
// the running database was not touched, so once it answers it goes back.
func (r *InPlaceRestore) returnUntouched(ctx context.Context, inst *domain.DatabaseInstance) {
	if inst.Status != string(domain.StatusActive) {
		return
	}
	err := r.probe.Probe(ctx, inst.ProjectID)
	if err == nil {
		err = r.closeAs(inst.ProjectID, domain.StatusActive, "", "")
	}
	if err != nil {
		log.Printf("in-place restore %s: return the untouched project: %v", inst.ProjectID, err)
	}
}

// resumeUnchanged returns a project whose database was never replaced to
// where it was: in service, or stopped as an earlier restore left it. One
// whose database still refuses writes is not in service, and says so until the
// recovery pass has opened it.
func (r *InPlaceRestore) resumeUnchanged(ctx context.Context, inst *domain.DatabaseInstance, cause error, release func() error) error {
	if err := release(); err != nil && inst.Status == string(domain.StatusActive) {
		return r.stopClosed(ctx, inst, errors.Join(cause, err))
	}
	status, step, reason := domain.StatusActive, "", ""
	if inst.Status != string(domain.StatusActive) {
		status, step, reason = domain.StatusRestoring, domain.RestoreStepRestoreStopped, inst.FailureReason
	} else if err := r.projects.RestartReplication(ctx, inst); err != nil {
		log.Printf("in-place restore %s: restart replication: %v", inst.ProjectID, err)
	}
	if err := r.closeAs(inst.ProjectID, status, step, reason); err != nil {
		return err
	}
	public := RestoreNotStarted
	if errors.Is(cause, ErrWALNotArchived) {
		public = RestoreLastWALNotStored
	}
	return &InPlaceRestoreError{Public: public, Cause: cause}
}

// reopen ends a restore that replaced nothing of a running project: the
// database is opened and the project returns to service. One that cannot be
// opened reads stopped, and says so, until the recovery pass has opened it.
func (r *InPlaceRestore) reopen(ctx context.Context, inst *domain.DatabaseInstance, cause error, release func() error) error {
	if err := release(); err != nil {
		return r.stopClosed(ctx, inst, errors.Join(cause, err))
	}
	// A write that fails leaves the row at the closing step, which the recovery pass returns.
	if err := r.closeAs(inst.ProjectID, domain.StatusActive, "", ""); err != nil {
		log.Printf("in-place restore %s: return the untouched project: %v", inst.ProjectID, err)
	}
	return cause
}

// safetyPoint is the copy of the database that is there. It is taken whatever
// state the project is in: a database that cannot be copied is not replaced.
func (r *InPlaceRestore) safetyPoint(ctx context.Context, cluster InPlaceCluster, inst *domain.DatabaseInstance) (*safetyBackup, error) {
	ReportRestoreProgress(ctx, domain.RestoreStepSafetyBackup)
	takenAt := time.Now().UTC()
	id, err := cluster.TakeSafetyBackup(ctx, inst)
	if err != nil {
		public, refused := backupRoomWords(err)
		if !refused {
			public = "the backup taken before replacing the database did not complete, so nothing was changed; try again"
		}
		return nil, &InPlaceRestoreError{Public: public, Cause: err}
	}
	if err := r.recordRestoreCopy(inst, id, restoreCopyBefore, takenAt); err != nil {
		return nil, &InPlaceRestoreError{Public: RestoreNotStarted, Cause: err}
	}
	target, err := cluster.InPlaceRecoveryTarget(ctx, inst, domain.RestoreRequest{BackupID: id})
	if err != nil {
		return nil, &InPlaceRestoreError{
			Public: "the backup taken before replacing the database cannot be restored, so nothing was changed; try again",
			Cause:  err,
		}
	}
	return &safetyBackup{id: id, target: target, takenAt: takenAt}, nil
}

type safetyBackup struct {
	id     string
	target map[string]interface{}
	// takenAt is how far target reaches: everything written before it is in it.
	takenAt time.Time
}

// replace swaps the database and proves the result: credentials back as
// filed, the app users signed out (not on the copy put back), a query answered
// with them, and replication running again.
func (r *InPlaceRestore) replace(ctx context.Context, cluster InPlaceCluster, inst *domain.DatabaseInstance, target map[string]interface{},
	putBack bool) error {
	// Its replication session would hold the old database's shutdown open,
	// and the slot it reads does not survive a recovery anyway.
	if err := r.projects.StopReplication(ctx, inst); err != nil {
		log.Printf("in-place restore %s: stop replication: %v", inst.ProjectID, err)
	}
	// The last look before the database is removed.
	if err := r.stillOurs(inst); err != nil {
		return err
	}
	if err := cluster.ReplaceDatabase(ctx, inst, target); err != nil {
		return fmt.Errorf("replace database: %w", err)
	}
	// From here: a backup begun earlier is of the database that was replaced.
	r.recordReplaced(inst, time.Now().UTC())
	ReportRestoreProgress(ctx, domain.RestoreStepChecking)
	if err := r.projects.ReapplyAccess(ctx, inst); errors.Is(err, ErrPreviewLoginPurge) {
		// The passwords are set back and the stray preview logins are locked; the next restore drops them.
		log.Printf(restoreLogLine, inst.ProjectID, err)
	} else if err != nil {
		return fmt.Errorf("reapply access: %w", err)
	}
	// The copy put back was taken with writes stopped: its sign-ins are the ones there were (EXC-1292).
	if !putBack {
		if err := r.projects.EndAppSignIns(ctx, inst); err != nil {
			return fmt.Errorf("end the app users' sign-ins: %w", err)
		}
	}
	// Only now that its logins match may customers sign in; the probe signs in as one (EXC-1293).
	if err := cluster.AdmitCustomers(ctx, inst); err != nil {
		return fmt.Errorf("open the replaced database: %w", err)
	}
	if err := r.probe.Probe(ctx, inst.ProjectID); err != nil {
		return fmt.Errorf("probe replaced database: %w", err)
	}
	captureErr := r.projects.RestartReplication(ctx, inst)
	r.projects.AnnounceDatabaseReplaced(ctx, inst.ProjectID)
	if captureErr != nil {
		return fmt.Errorf(wrappedPair, errCaptureNotRestarted, captureErr)
	}
	return nil
}

// rollBack puts the safety backup back after a replace that failed. Without
// one, or when that fails too, the project stays stopped and says how to get
// its data back.
func (r *InPlaceRestore) rollBack(ctx context.Context, cluster InPlaceCluster, inst *domain.DatabaseInstance, safety *safetyBackup,
	before databaseState, cause error, release func() error) error {
	if safety == nil {
		return r.stopAsItWas(inst, cause)
	}
	// Asked of the cluster again, whatever the failure said about itself.
	if untouched, err := stillThere(ctx, cluster, inst, before); untouched {
		return r.resumeUnchanged(ctx, inst, cause, release)
	} else if err != nil {
		return r.stopUnverified(ctx, inst, errors.Join(cause, err))
	}
	// The replace failed, but the database it was to replace is gone all the same.
	r.recordReplaced(inst, time.Now().UTC())
	// A copy of a stopped project's database is not proven to be the
	// customer's own, so it is kept and named but never put back.
	if inst.Status != string(domain.StatusActive) {
		return r.stop(inst, inst.FailureReason, cause)
	}
	ReportRestoreProgress(ctx, domain.RestoreStepRollingBack)
	if err := awaitFirewall(ctx, cluster, cause); err != nil {
		return r.stop(inst, fmt.Sprintf(RestoreFirewallDownFormat, safety.id), errors.Join(cause, err))
	}
	kept, err := r.keepRebuilt(ctx, cluster, inst, cause)
	switch {
	case errors.Is(err, errRunLost):
		return unfinished(safety, errors.Join(cause, err))
	case err != nil:
		return r.stopKept(ctx, inst, safety, errors.Join(cause, err))
	}
	err = r.replace(withExpendableLastWAL(ctx), cluster, inst, safety.target, true)
	if errors.Is(err, ErrDatabaseUnverified) {
		return r.stopUnverified(ctx, inst, errors.Join(cause, err))
	} else if errors.Is(err, errRunLost) {
		return unfinished(safety, errors.Join(cause, err))
	} else if err != nil && !errors.Is(err, errCaptureNotRestarted) {
		return r.stopNotPutBack(inst, safety, kept, errors.Join(cause, err))
	}
	if err := r.finishedRepairingCapture(ctx, inst, safety, err); err != nil {
		return err
	}
	answer := putBackAnswer(cause)
	return &InPlaceRestoreError{
		Public: withCheckedCopy(fmt.Sprintf(answer, safety.takenAt.Format(time.RFC3339), safety.id), kept),
		Cause:  cause,
	}
}

// stopAsItWas leaves stopped a project that had no database to back up.
func (r *InPlaceRestore) stopAsItWas(inst *domain.DatabaseInstance, cause error) error {
	reason := RestoreStoppedReason
	// The backup an earlier failure named is still the way back.
	if inst.CurrentStep == domain.RestoreStepRestoreStopped && inst.FailureReason != "" {
		reason = inst.FailureReason
	}
	return r.stop(inst, reason, cause)
}

// stopNotPutBack leaves the project stopped, naming the backup that holds its
// data from before the restore.
func (r *InPlaceRestore) stopNotPutBack(inst *domain.DatabaseInstance, safety *safetyBackup, kept string, cause error) error {
	return r.stop(inst, withCheckedCopy(fmt.Sprintf(RestoreNotPutBackFormat, safety.id), kept), cause)
}

// stopClosed leaves stopped a project whose database could not be opened
// again, and tells staff at once.
func (r *InPlaceRestore) stopClosed(ctx context.Context, inst *domain.DatabaseInstance, cause error) error {
	if r.alerter != nil {
		r.alerter.DatabaseUnopened(context.WithoutCancel(ctx), inst.ProjectID)
	}
	return r.stop(inst, RestoreWritesStillStopped, cause)
}

// stop leaves the project stopped with reason, which is also what is said.
func (r *InPlaceRestore) stop(inst *domain.DatabaseInstance, reason string, cause error) error {
	if err := r.closeAs(inst.ProjectID, domain.StatusRestoring, domain.RestoreStepRestoreStopped, reason); err != nil {
		log.Printf("in-place restore %s: record failure: %v", inst.ProjectID, err)
	}
	return &InPlaceRestoreError{Public: reason, Cause: cause}
}

// awaitFirewall waits, after a start the host firewall refused, for one that
// will be allowed.
func awaitFirewall(ctx context.Context, cluster InPlaceCluster, cause error) error {
	waiter, ok := cluster.(HostFirewallWaiter)
	if !ok || !errors.Is(cause, provisioner.ErrHostFirewallDown) {
		return nil
	}
	return waiter.WaitHostFirewall(ctx)
}

// setStatus writes the project's status from its current row, leaving its
// deletion protection and everything else as they are, and tells the
// observers.
func (r *InPlaceRestore) setStatus(projectID string, status domain.ProvisioningStage, step, reason string) error {
	row, err := r.projectRow(projectID)
	if err != nil {
		return err
	}
	row.Status, row.CurrentStep, row.FailureReason = string(status), step, reason
	return r.recorded(projectID, status, r.instances.Update(row))
}

// toReplacing records that the database is about to be replaced. A run that
// closed it may only go on while the row is still the one it closed.
func (r *InPlaceRestore) toReplacing(inst *domain.DatabaseInstance, running bool, reason string, kept *safetyBackup) error {
	// A database that was not closed may be newer than any backup the page
	// names, and success clears the page: the copy's name is kept beside it.
	if !running {
		return r.stoppedToReplacing(inst, reason, kept)
	}
	row, err := r.projectRow(inst.ProjectID)
	if err != nil {
		return err
	}
	row.Status, row.CurrentStep, row.FailureReason = string(domain.StatusRestoring), domain.RestoreStepReplacing, reason
	row.RollbackLog = inst.RollbackLog
	err = r.instances.UpdateRestoreRun(row, domain.RestoreStepStoppingWrites, inst.RollbackLog)
	if errors.Is(err, storage.ErrProjectStatusChanged) {
		return errors.Join(errRunLost, err)
	}
	return r.recorded(inst.ProjectID, domain.StatusRestoring, err)
}

// recordStatusFailed names the status that could not be written on a project.
const recordStatusFailed = "record project %s %s: %w"

// closingWriteWaits are the pauses between tries of the write that ends a
// restore: long enough to outlast a platform database failover.
var closingWriteWaits = []time.Duration{
	time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second,
	15 * time.Second, 30 * time.Second, 30 * time.Second,
}

// closeAs records how a restore ended. It is tried again, under the lease this
// run holds, because what it proved about the database is known only here. A
// project that is no longer RESTORING is someone else's and is left alone.
// Past the last try the recovery pass settles the row as stopped.
func (r *InPlaceRestore) closeAs(projectID string, status domain.ProvisioningStage, step, reason string) error {
	return r.retried(projectID, func() error { return r.tryClose(projectID, status, step, reason) })
}

// retried makes a closing write until it lands or the row is someone else's.
func (r *InPlaceRestore) retried(projectID string, write func() error) error {
	err := write()
	for _, wait := range closingWriteWaits {
		if err == nil || errors.Is(err, storage.ErrProjectStatusChanged) || errors.Is(err, storage.ErrProjectDeleting) {
			break
		}
		log.Printf("in-place restore %s: %v; trying again", projectID, err)
		<-r.after(wait)
		err = write()
	}
	return err
}

func (r *InPlaceRestore) tryClose(projectID string, status domain.ProvisioningStage, step, reason string) error {
	row, err := r.projectRow(projectID)
	if err != nil {
		return err
	}
	// An earlier try landed and only its answer was lost.
	if row.Status == string(status) && row.CurrentStep == step && row.FailureReason == reason {
		return r.recorded(projectID, status, nil)
	}
	if row.Status != string(domain.StatusRestoring) {
		return fmt.Errorf(recordStatusFailed, projectID, status, storage.ErrProjectStatusChanged)
	}
	row.Status, row.CurrentStep, row.FailureReason = string(status), step, reason
	return r.recorded(projectID, status, r.instances.UpdateIfStatus(row, string(domain.StatusRestoring)))
}

func (r *InPlaceRestore) projectRow(projectID string) (*domain.DatabaseInstance, error) {
	row, err := r.instances.FindByProjectID(projectID)
	if err != nil || row == nil {
		return nil, fmt.Errorf(readProjectFailed, projectID, errors.Join(err, storage.ErrProjectNotFound))
	}
	return row, nil
}

// recorded tells the observers of a status that was written.
func (r *InPlaceRestore) recorded(projectID string, status domain.ProvisioningStage, err error) error {
	if err != nil {
		return fmt.Errorf(recordStatusFailed, projectID, status, err)
	}
	for _, o := range r.observers {
		o.ProjectStatusChanged(projectID, string(status))
	}
	return nil
}
