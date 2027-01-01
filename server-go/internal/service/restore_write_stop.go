package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// DatabaseWriteStopper is how a deployment holds a database still while it is
// copied and replaced, so that putting the copy back loses nothing (EXC-1219).
type DatabaseWriteStopper interface {
	// StopWrites stops customers' writes into the running database.
	StopWrites(ctx context.Context, inst *domain.DatabaseInstance) error
	// ResumeWrites undoes StopWrites. It is safe to repeat; a database that is
	// gone or was replaced needs nothing.
	ResumeWrites(ctx context.Context, inst *domain.DatabaseInstance) error
}

// ErrNothingClosed marks a stop that failed before it changed anything.
var ErrNothingClosed = errors.New("nothing was closed")

// errStillOpening is a stop refused because an earlier run may still let writes in.
var errStillOpening = fmt.Errorf("%w: an earlier run is still opening the database", ErrNothingClosed)

// errRunLost is a restore that no longer owns its project's row.
var errRunLost = errors.New("another server took the project over; nothing was replaced")

// How long stopping writes may take before a restore gives up, nothing
// replaced, and how long one try to open them again may take.
const (
	writeStopLimit   = 45 * time.Second
	openingPollEvery = 5 * time.Second
	writeResumeLimit = 30 * time.Second
)

const restoreLogLine = "in-place restore %s: %v"

// writesStopped names the record, kept with the project's cleanup results,
// that says writes may be stopped. It is written before they are.
const writesStopped = "restore-writes-stopped"

func writesStoppedOn(inst *domain.DatabaseInstance) bool {
	return slices.ContainsFunc(parseRollbackLog(inst.RollbackLog), isWritesStopped)
}

func isWritesStopped(r provisioner.CleanupResult) bool { return r.Name == writesStopped }

// stopOwner is the run whose stop rollbackLog records, or "".
func stopOwner(rollbackLog string) string {
	records := parseRollbackLog(rollbackLog)
	if i := slices.IndexFunc(records, isWritesStopped); i >= 0 {
		return records[i].ForFailure
	}
	return ""
}

func newStopRun() string { return strconv.FormatInt(time.Now().UnixNano(), 36) }

// withWritesStopped is rollbackLog with run's record added, or with no record
// when run is "".
func withWritesStopped(rollbackLog, run string) (string, error) {
	records := slices.DeleteFunc(parseRollbackLog(rollbackLog), isWritesStopped)
	if run != "" {
		records = append(records, provisioner.CleanupResult{Name: writesStopped, OK: true, ForFailure: run})
	}
	return encodeRecords(records)
}

func withCaptureDown(rollbackLog string, down bool) (string, error) {
	records := slices.DeleteFunc(parseRollbackLog(rollbackLog), isCaptureDown)
	if down {
		// Since when it is down, for the alert.
		records = append(records, provisioner.CleanupResult{Name: captureDown, OK: true, ForFailure: time.Now().UTC().Format(time.RFC3339)})
	}
	return encodeRecords(records)
}

func encodeRecords(records []provisioner.CleanupResult) (string, error) {
	if len(records) == 0 {
		return "", nil
	}
	raw, err := json.Marshal(records)
	if err != nil {
		return "", fmt.Errorf("record the stopped writes: %w", err)
	}
	return string(raw), nil
}

// ResumeWrites lets writes in again on a project's database, for the recovery
// pass. A deployment that cannot replace a database never stopped them.
func (s *BackupService) ResumeWrites(ctx context.Context, inst *domain.DatabaseInstance) error {
	adapter, err := s.adapterFor(inst)
	if err != nil {
		return err
	}
	cluster, ok := adapter.(InPlaceCluster)
	if !ok {
		return nil
	}
	return cluster.ResumeWrites(ctx, inst)
}

// stopWrites closes the database, each try within writeStopLimit. An opening under way is waited for, not closed over.
// The lease can drop during a wait, and whoever takes the project then may put it back in service: each wait ends
// with asking for the run's own lease, before the next try.
func (r *InPlaceRestore) stopWrites(ctx context.Context, cluster InPlaceCluster, inst *domain.DatabaseInstance) error {
	try := func() error {
		stopCtx, cancel := context.WithTimeout(ctx, writeStopLimit)
		defer cancel()
		return cluster.StopWrites(stopCtx, inst)
	}
	err := try()
	for waited := time.Duration(0); errors.Is(err, errStillOpening) && waited <= openingUnderWay; waited += openingPollEvery {
		select {
		case <-ctx.Done():
			return err
		case <-r.after(openingPollEvery):
			if !ownLeaseAlive(ctx) {
				return errors.Join(ErrNothingClosed, errRunLost)
			}
			err = try()
		}
	}
	return err
}

// holdWrites stops writes on the database closeProject put on record. The returned release is never nil, lets writes in
// the first time it is called, and answers how that went.
func (r *InPlaceRestore) holdWrites(ctx context.Context, cluster InPlaceCluster, inst *domain.DatabaseInstance) (func() error, error) {
	ReportRestoreProgress(ctx, domain.RestoreStepStoppingWrites)
	run := stopOwner(inst.RollbackLog)
	release := sync.OnceValue(func() error { return r.releaseWrites(context.WithoutCancel(ctx), cluster, inst, run) })
	if err := r.stopWrites(ctx, cluster, inst); errors.Is(err, ErrNothingClosed) {
		if ferr := r.forgetStoppedWrites(inst.ProjectID, run); ferr != nil {
			log.Printf(restoreLogLine, inst.ProjectID, ferr)
		}
		return func() error { return nil }, fmt.Errorf("stop writes: %w", err)
	} else if err != nil {
		return release, fmt.Errorf("stop writes: %w", err)
	}
	return release, nil
}

// stillOurs reads the row again before something that cannot be taken back.
// A run that stopped nothing holds no record to compare.
func (r *InPlaceRestore) stillOurs(inst *domain.DatabaseInstance) error {
	if stopOwner(inst.RollbackLog) == "" {
		return nil
	}
	row, err := r.projectRow(inst.ProjectID)
	if err != nil {
		return errors.Join(errRunLost, err)
	}
	if row.Status != string(domain.StatusRestoring) || row.CurrentStep != domain.RestoreStepReplacing || row.RollbackLog != inst.RollbackLog {
		// Read and answered: asking again would say the same.
		return errors.Join(errRunLost, storage.ErrProjectStatusChanged)
	}
	return nil
}

// closeProject records, in one write and before anything is stopped, that the
// project's writes may be stopped. A running one goes out of service with it;
// a stopped one stays as it reads. inst then carries the record, which names
// this run.
func (r *InPlaceRestore) closeProject(inst *domain.DatabaseInstance, running bool) error {
	projectID := inst.ProjectID
	row, err := r.projectRow(projectID)
	if err != nil {
		return err
	}
	if row.RollbackLog, err = withWritesStopped(row.RollbackLog, newStopRun()); err != nil {
		return err
	}
	expected := inst.Status
	if running {
		row.Status, row.CurrentStep = string(domain.StatusRestoring), domain.RestoreStepStoppingWrites
	}
	inst.RollbackLog = row.RollbackLog
	return r.recorded(projectID, domain.ProvisioningStage(row.Status), r.instances.UpdateIfStatus(row, expected))
}

// releaseWrites lets writes in again. What fails stays on record, and the
// recovery pass tries it again. A stop another run has made since is its own.
func (r *InPlaceRestore) releaseWrites(ctx context.Context, cluster InPlaceCluster, inst *domain.DatabaseInstance, run string) error {
	if row, err := r.projectRow(inst.ProjectID); err == nil {
		if owner := stopOwner(row.RollbackLog); owner != "" && owner != run {
			return nil
		}
	}
	ctx, cancel := context.WithTimeout(ctx, writeResumeLimit)
	defer cancel()
	err := cluster.ResumeWrites(ctx, inst)
	if err != nil {
		log.Printf("ERROR: in-place restore %s: writes are not open again yet: %v", inst.ProjectID, err)
		return err
	}
	// Writes are open: a record that stays only makes the recovery pass look again.
	if err := r.forgetStoppedWrites(inst.ProjectID, run); err != nil {
		log.Printf(restoreLogLine, inst.ProjectID, err)
	}
	return nil
}

func (r *InPlaceRestore) forgetStoppedWrites(projectID, run string) error {
	row, err := r.projectRow(projectID)
	if err != nil || stopOwner(row.RollbackLog) != run {
		return err
	}
	// A project left closed by an earlier restore goes back into service when
	// the recovery pass finds the record; taken away here, it would stay out.
	if row.Status == string(domain.StatusRestoring) && row.FailureReason == RestoreWritesStillStopped {
		return nil
	}
	if row.RollbackLog, err = withWritesStopped(row.RollbackLog, ""); err != nil {
		return err
	}
	if err := r.instances.UpdateIfStatus(row, row.Status); err != nil {
		return fmt.Errorf("record the opened database of %s: %w", projectID, err)
	}
	return nil
}

// restoreWriteParts is what ProvisioningService holds for stopped writes.
type restoreWriteParts struct {
	older RemovalGate
	keyRevocationsHolder
	// resumeWrites opens a database a restore stopped writes on (EXC-1219).
	resumeWrites atomic.Pointer[func(context.Context, *domain.DatabaseInstance) error]
	// restoreAlerts is told what the recovery pass finds and opens.
	restoreAlerts atomic.Pointer[RestoreAlerter]
	// restartCapture replaces RestartReplication in tests.
	restartCapture func(context.Context, *domain.DatabaseInstance) error
	finishRestored atomic.Pointer[restoreFinisher]
}

// AddDeletionObserver registers an observer of teardown claims.
func (s *ProvisioningService) AddDeletionObserver(o DeletionObserver) {
	s.deletionObservers = append(s.deletionObservers, o)
}

// SetRestoreWriteResumer wires how the recovery pass lets writes in again. The
// pass is already running when the backups are wired.
func (s *ProvisioningService) SetRestoreWriteResumer(resume func(context.Context, *domain.DatabaseInstance) error) {
	s.resumeWrites.Store(&resume)
}

// SetRestoreAlerter wires staff alerts into the recovery pass.
func (s *ProvisioningService) SetRestoreAlerter(alerter RestoreAlerter) {
	s.restoreAlerts.Store(&alerter)
}

func (s *ProvisioningService) restoreAlert(tell func(RestoreAlerter)) {
	if alerter := s.restoreAlerts.Load(); alerter != nil && *alerter != nil {
		tell(*alerter)
	}
}

// resumeAbandonedWrites lets writes in again on a project whose restore ended,
// or died, without doing so.
func (s *ProvisioningService) resumeAbandonedWrites(ctx context.Context, projectID string) {
	resume := s.resumeWrites.Load()
	if resume == nil {
		return
	}
	release, claimed, err := s.claimer().Claim(ctx, projectID, OperationRestore)
	if err != nil || !claimed {
		if err != nil {
			log.Printf("resume writes of %s: claim the project: %v", projectID, err)
		}
		return
	}
	defer release()
	// Read again under the lease: the run may have released them since.
	inst, err := s.store.FindByProjectID(projectID)
	if err != nil || inst == nil || !leftStopped(inst) {
		return
	}
	resumeCtx, cancel := context.WithTimeout(ctx, writeResumeLimit)
	defer cancel()
	if err := (*resume)(resumeCtx, inst); err != nil {
		log.Printf("ERROR: resume writes of %s: %v", projectID, err)
		s.stopUnopened(ctx, inst)
		return
	}
	if err := s.recordWritesResumed(ctx, inst); err != nil {
		log.Printf("ERROR: record the resumed writes of %s: %v", projectID, err)
	}
}

// closing is a row whose run had not reached the replace.
func closing(inst *domain.DatabaseInstance) bool {
	return inst.Status == string(domain.StatusRestoring) && inst.CurrentStep == domain.RestoreStepStoppingWrites
}

func leftStopped(inst *domain.DatabaseInstance) bool { return writesStoppedOn(inst) || closing(inst) }

// stopUnopened makes a project whose database cannot be opened one the
// customer can restore into: a database that does not answer is when they need
// to. The pass goes on trying to open it.
func (s *ProvisioningService) stopUnopened(ctx context.Context, inst *domain.DatabaseInstance) {
	if !closing(inst) {
		return
	}
	if err := s.store.RecordRestoreInterrupted(inst.ProjectID, domain.RestoreStepRestoreStopped, RestoreWritesStillStopped); err != nil {
		log.Printf("recover interrupted restore of %s: mark it stopped: %v", inst.ProjectID, err)
	}
	s.restoreAlert(func(a RestoreAlerter) { a.DatabaseUnopened(ctx, inst.ProjectID) })
}

// recordWritesResumed takes the record away.
func (s *ProvisioningService) recordWritesResumed(ctx context.Context, inst *domain.DatabaseInstance) error {
	records, err := withWritesStopped(inst.RollbackLog, "")
	if err != nil {
		return err
	}
	inst.RollbackLog = records
	status := inst.Status
	// Nothing was replaced: the project goes back into service.
	untouched := closing(inst) || status == string(domain.StatusRestoring) &&
		inst.CurrentStep == domain.RestoreStepRestoreStopped && inst.FailureReason == RestoreWritesStillStopped
	if untouched {
		inst.Status, inst.CurrentStep, inst.FailureReason = string(domain.StatusActive), "", ""
		if err := s.RestartReplication(ctx, inst); err != nil {
			log.Printf("restart replication of %s: %v", inst.ProjectID, err)
		}
	}
	if err := s.store.UpdateIfStatus(inst, status); err != nil || !untouched {
		return err
	}
	s.restoreAlert(func(a RestoreAlerter) { a.DatabaseVerified(ctx, inst.ProjectID) })
	return nil
}
