package service

import (
	"context"
	"errors"
	"fmt"
	"log"
	"slices"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// EXC-1370: once a restored database has been opened to customers, the safety copy is never put back over it:
// what they have written since would be lost. The run records that it is opening the database before it does,
// and the recovery pass finishes what the run did not, whether it failed or its process stopped.

var (
	// errOpenedUnfinished is a replaced database that is, or may be, open to customers and was not proved usable.
	errOpenedUnfinished = errors.New("the restored database is open and was not proved usable")
	errNotOpened        = errors.New("the restored database was never opened")
)

// The database is open with its data; the recovery pass starts the project once it answers.
const (
	RestoreOpenedUncheckedReason = "the restore put your data in place, but we could not yet check the database. The project starts by itself once it answers; if it does not, restore again from Backups"
	RestoreOpenedUncheckedFormat = RestoreOpenedUncheckedReason + ". The data from just before this restore is in backup %s"
	// RestorePutBackUncheckedFormat is where what was opened is the copy from before the restore.
	RestorePutBackUncheckedFormat = "the restore did not complete. We put your data from before it back, but we could not yet check the database. The project starts by itself once it answers; if it does not, restore again from Backups. That data is in backup %s"
)

// clusterRewrite makes of a database's cluster the one to write, and says whether it differs.
type clusterRewrite = func(*unstructured.Unstructured) (*unstructured.Unstructured, bool)

// sendOpening has write make the change that opens. Once that write was sent the database counts as opened,
// whatever answered: it may still land, so nothing is ever put back over it (EXC-1370).
func sendOpening(write func(clusterRewrite) error, open clusterRewrite) error {
	sent := false
	err := write(func(live *unstructured.Unstructured) (*unstructured.Unstructured, bool) {
		opened, differs := open(live)
		sent = sent || differs
		return opened, differs
	})
	if err != nil && sent {
		return fmt.Errorf(wrappedPair, errOpenedUnfinished, err)
	}
	return err
}

// finishOpeningLimit bounds one look of the recovery pass, which has other projects to get to.
const finishOpeningLimit = 30 * time.Second

// openingFinisher is a cluster that can say later whether a database it opened serves.
type openingFinisher interface {
	FinishOpening(ctx context.Context, inst *domain.DatabaseInstance) error
}

// openingRecord names the record, kept with the project's cleanup results, of a restore that went on to open
// its database. It stays until the project runs again: a later restore that replaces nothing leaves the pass
// able to start it, and one that rebuilds leaves a shut database, which the pass does not start.
const openingRecord = "restore-opening"

func isOpeningRecord(r provisioner.CleanupResult) bool { return r.Name == openingRecord }

func openingRecorded(inst *domain.DatabaseInstance) bool {
	return slices.ContainsFunc(parseRollbackLog(inst.RollbackLog), isOpeningRecord)
}

func withOpening(rollbackLog string, opening bool) (string, error) {
	records := parseRollbackLog(rollbackLog)
	if !opening && !slices.ContainsFunc(records, isOpeningRecord) {
		return rollbackLog, nil
	}
	records = slices.DeleteFunc(records, isOpeningRecord)
	if opening {
		records = append(records, provisioner.CleanupResult{Name: openingRecord, OK: true})
	}
	return encodeRecords(records)
}

func (r *InPlaceRestore) recordOpening(inst *domain.DatabaseInstance, opening bool) error {
	change := func(rollbackLog string) (string, error) { return withOpening(rollbackLog, opening) }
	return r.retried(inst.ProjectID, func() error { return r.recordOnProject(inst, change) })
}

// openReplaced lets customers in and proves the database. Where the cluster can finish that later, the record
// is written first and a failure once it is open is errOpenedUnfinished.
func (r *InPlaceRestore) openReplaced(ctx context.Context, cluster InPlaceCluster, inst *domain.DatabaseInstance,
	putBack bool) error {
	_, finishes := cluster.(openingFinisher)
	if finishes {
		if err := r.recordBeforeOpening(inst, putBack); err != nil {
			return err
		}
	}
	if err := cluster.AdmitCustomers(ctx, inst); err != nil {
		return fmt.Errorf("open the replaced database: %w", err)
	}
	err := r.probe.Probe(ctx, inst.ProjectID)
	if err == nil {
		return nil
	}
	if finishes {
		return fmt.Errorf("%w: probe replaced database: %w", errOpenedUnfinished, err)
	}
	return fmt.Errorf("probe replaced database: %w", err)
}

// recordBeforeOpening writes the record. A restored database is not opened without it. The copy put back is,
// as long as the project is still this run's: nothing is ever put over it, so there is nothing to protect.
func (r *InPlaceRestore) recordBeforeOpening(inst *domain.DatabaseInstance, putBack bool) error {
	err := r.recordOpening(inst, true)
	if err == nil {
		return nil
	}
	if !putBack || errors.Is(err, storage.ErrProjectStatusChanged) || errors.Is(err, storage.ErrProjectDeleting) {
		return fmt.Errorf("record that the database is being opened: %w", err)
	}
	log.Printf("in-place restore %s: record that the copy put back is being opened: %v", inst.ProjectID, err)
	return nil
}

// stopOpened leaves stopped, for the recovery pass to start, a project whose database is open and not proved.
func (r *InPlaceRestore) stopOpened(ctx context.Context, inst *domain.DatabaseInstance, safety *safetyBackup,
	format string, cause error) error {
	log.Printf("ERROR: in-place restore %s: %v; nothing is put back, it is checked again", inst.ProjectID, cause)
	if r.alerter != nil {
		r.alerter.DatabaseUnverified(ctx, inst.ProjectID)
	}
	// A copy put back may have been opened while the record could not be written.
	if !openingRecorded(inst) {
		if err := r.recordOpening(inst, true); err != nil {
			log.Printf(restoreLogLine, inst.ProjectID, err)
		}
	}
	reason := RestoreOpenedUncheckedReason
	if safety != nil {
		reason = fmt.Sprintf(format, safety.id)
	}
	return r.stop(inst, reason, cause)
}

// restoreFinisher is how the recovery pass checks an opened database, and who is told it runs again.
type restoreFinisher struct {
	check func(context.Context, *domain.DatabaseInstance) error
	// backUp takes the rebuilt database's first backup, which the run left out of a project it left stopped.
	backUp    func(context.Context, *domain.DatabaseInstance)
	observers []StatusObserver
}

// SetRestoreOpeningFinisher wires it. The pass is already running when the backups are wired.
func (s *ProvisioningService) SetRestoreOpeningFinisher(check func(context.Context, *domain.DatabaseInstance) error,
	backUp func(context.Context, *domain.DatabaseInstance), observers ...StatusObserver) {
	s.finishRestored.Store(&restoreFinisher{check: check, backUp: backUp, observers: observers})
}

// openingLeft is a stopped project whose database a restore went on to open. One whose writes are still
// stopped is broken in another way and is left as it is.
func openingLeft(inst *domain.DatabaseInstance) bool {
	return inst.Status == string(domain.StatusRestoring) && inst.CurrentStep == domain.RestoreStepRestoreStopped &&
		openingRecorded(inst) && !writesStoppedOn(inst)
}

// finishCheckLimit ends a check that does not answer: it holds the project, and its customer's restore with it.
const finishCheckLimit = 2 * time.Minute

// finishOpening marks such a project running once its database serves and answers with its login.
func (s *ProvisioningService) finishOpening(ctx context.Context, projectID string) {
	finisher := s.finishRestored.Load()
	if finisher == nil {
		return
	}
	// Read before the lease is taken: most projects have nothing to finish.
	if seen, err := s.store.FindByProjectID(projectID); err != nil || seen == nil || !openingLeft(seen) {
		return
	}
	release, claimed, err := s.claimer().Claim(ctx, projectID, OperationRestore)
	if err != nil {
		log.Printf("finish the restore of %s: claim the project: %v", projectID, err)
	}
	if err != nil || !claimed {
		return
	}
	defer release()
	inst, err := s.store.FindByProjectID(projectID)
	if err != nil || inst == nil || !openingLeft(inst) {
		return
	}
	checkCtx, cancel := context.WithTimeout(ctx, finishCheckLimit)
	defer cancel()
	if err := finisher.check(checkCtx, inst); err != nil {
		log.Printf("ERROR: finish the restore of %s: %v", projectID, err)
		if !errors.Is(err, errNotOpened) {
			s.restoreAlert(func(a RestoreAlerter) { a.DatabaseUnverified(ctx, projectID) })
		}
		return
	}
	s.startFinished(ctx, inst, finisher)
}

func (s *ProvisioningService) startFinished(ctx context.Context, inst *domain.DatabaseInstance, finisher *restoreFinisher) {
	before := inst.RollbackLog
	records, err := withOpening(before, false)
	if err == nil {
		// The run stopped the change capture to replace the database; the next pass starts it.
		records, err = withCaptureDown(records, true)
	}
	if err == nil {
		inst.Status, inst.CurrentStep, inst.FailureReason = string(domain.StatusActive), "", ""
		inst.RollbackLog = records
		err = s.store.UpdateRestoreRun(inst, domain.RestoreStepRestoreStopped, before)
	}
	if err != nil {
		log.Printf("ERROR: finish the restore of %s: mark it running: %v", inst.ProjectID, err)
		return
	}
	for _, o := range finisher.observers {
		o.ProjectStatusChanged(inst.ProjectID, inst.Status)
	}
	s.restoreAlert(func(a RestoreAlerter) { a.DatabaseVerified(ctx, inst.ProjectID) })
	s.AnnounceDatabaseReplaced(ctx, inst.ProjectID)
	finisher.backUp(ctx, inst)
}

// FinishOpening checks, for the recovery pass, a database a restore opened: it serves, and it answers with the
// project's own login.
func (s *BackupService) FinishOpening(ctx context.Context, inst *domain.DatabaseInstance) error {
	adapter, err := s.adapterFor(inst)
	if err != nil {
		return err
	}
	finisher, ok := adapter.(openingFinisher)
	if !ok || s.inPlace == nil {
		return fmt.Errorf("%s: this deployment cannot check a restored database", inst.ProjectID)
	}
	if err := finisher.FinishOpening(ctx, inst); err != nil {
		return err
	}
	if err := s.inPlace.probe.Probe(ctx, inst.ProjectID); err != nil {
		return fmt.Errorf("probe replaced database: %w", err)
	}
	return nil
}

// BackUpOpened starts that first backup, the way a restore that closed its project does.
func (s *BackupService) BackUpOpened(ctx context.Context, inst *domain.DatabaseInstance) {
	adapter, err := s.adapterFor(inst)
	if err != nil {
		log.Printf("ERROR: back up the restored database of %s: %v", inst.ProjectID, err)
		return
	}
	if cluster, ok := adapter.(InPlaceCluster); ok && s.inPlace != nil {
		s.inPlace.backUpReplaced(ctx, cluster, inst.ProjectID)
	}
}
