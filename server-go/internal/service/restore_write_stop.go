package service

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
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

// How long stopping writes may take before a restore gives up, nothing
// replaced, and how long one try to open them again may take.
const (
	writeStopLimit   = 45 * time.Second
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

// withWritesStopped is rollbackLog with the record added or taken out.
func withWritesStopped(rollbackLog string, stopped bool) (string, error) {
	records := slices.DeleteFunc(parseRollbackLog(rollbackLog), isWritesStopped)
	if stopped {
		records = append(records, provisioner.CleanupResult{Name: writesStopped, OK: true})
	}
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

// holdWrites stops writes on a project out of service. The returned release is never nil, lets writes in
// the first time it is called, and answers how that went.
func (r *InPlaceRestore) holdWrites(ctx context.Context, cluster InPlaceCluster, inst *domain.DatabaseInstance) (func() error, error) {
	ReportRestoreProgress(ctx, domain.RestoreStepStoppingWrites)
	release := sync.OnceValue(func() error { return r.releaseWrites(context.WithoutCancel(ctx), cluster, inst) })
	stopCtx, cancel := context.WithTimeout(ctx, writeStopLimit)
	defer cancel()
	if err := cluster.StopWrites(stopCtx, inst); err != nil {
		return release, fmt.Errorf("stop writes: %w", err)
	}
	return release, nil
}

// closeProject records, in one write and before anything is stopped, that the
// project is out of service and that its writes may be stopped.
func (r *InPlaceRestore) closeProject(projectID string) error {
	row, err := r.projectRow(projectID)
	if err != nil {
		return err
	}
	if row.RollbackLog, err = withWritesStopped(row.RollbackLog, true); err != nil {
		return err
	}
	row.Status, row.CurrentStep = string(domain.StatusRestoring), domain.RestoreStepStoppingWrites
	return r.recorded(projectID, domain.StatusRestoring, r.instances.UpdateIfStatus(row, string(domain.StatusActive)))
}

// releaseWrites lets writes in again. What fails stays on record, and the
// recovery pass tries it again.
func (r *InPlaceRestore) releaseWrites(ctx context.Context, cluster InPlaceCluster, inst *domain.DatabaseInstance) error {
	ctx, cancel := context.WithTimeout(ctx, writeResumeLimit)
	defer cancel()
	err := cluster.ResumeWrites(ctx, inst)
	if err != nil {
		log.Printf("ERROR: in-place restore %s: writes are not open again yet: %v", inst.ProjectID, err)
		return err
	}
	// Writes are open: a record that stays only makes the recovery pass look again.
	if err := r.forgetStoppedWrites(inst.ProjectID); err != nil {
		log.Printf(restoreLogLine, inst.ProjectID, err)
	}
	return nil
}

func (r *InPlaceRestore) forgetStoppedWrites(projectID string) error {
	row, err := r.projectRow(projectID)
	if err != nil {
		return err
	}
	if row.RollbackLog, err = withWritesStopped(row.RollbackLog, false); err != nil {
		return err
	}
	if err := r.instances.UpdateIfStatus(row, row.Status); err != nil {
		return fmt.Errorf("record the opened database of %s: %w", projectID, err)
	}
	return nil
}

// restoreWriteParts is what ProvisioningService holds for stopped writes.
type restoreWriteParts struct {
	// resumeWrites opens a database a restore stopped writes on (EXC-1219).
	resumeWrites atomic.Pointer[func(context.Context, *domain.DatabaseInstance) error]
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

// recordWritesResumed takes the record away.
func (s *ProvisioningService) recordWritesResumed(ctx context.Context, inst *domain.DatabaseInstance) error {
	records, err := withWritesStopped(inst.RollbackLog, false)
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
	return s.store.UpdateIfStatus(inst, status)
}
