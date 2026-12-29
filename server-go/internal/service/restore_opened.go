package service

import (
	"context"
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"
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
	// errNotLetIn is one whose opening was sent for as long as it is tried, and still reads shut.
	errNotLetIn = fmt.Errorf("%w: the write that opens it did not land", errOpenedUnfinished)
)

// The database is open with its data; the recovery pass starts the project once it answers.
const (
	RestoreOpenedUncheckedReason = "the restore put your data in place, but we could not yet check the database. The project starts by itself once it answers; you do not need to restore again, and if it does not start, tell us"
	RestoreOpenedUncheckedFormat = RestoreOpenedUncheckedReason + ". The data from just before this restore is in backup %s"
	// RestorePutBackUncheckedFormat is where what was opened is the copy from before the restore.
	RestorePutBackUncheckedFormat = "the restore did not complete. We put your data from before it back, but we could not yet check the database. The project starts by itself once it answers; you do not need to restore again, and if it does not start, tell us. That data is in backup %s"
)

// How those read before EXC-1395; rows written then still hold them.
const (
	RestoreOpenedUncheckedReasonBefore = "the restore put your data in place, but we could not yet check the database. The project starts by itself once it answers; if it does not, restore again from Backups"
	RestoreOpenedUncheckedFormatBefore = RestoreOpenedUncheckedReasonBefore + ". The data from just before this restore is in backup %s"
	RestorePutBackUncheckedBefore      = "the restore did not complete. We put your data from before it back, but we could not yet check the database. The project starts by itself once it answers; if it does not, restore again from Backups. That data is in backup %s"
)

// Where the database reads shut after every try, nothing starts the project by itself.
const (
	RestoreNotOpenedReason        = "the restore put your data in place, but we could not open the database. Restore again from Backups"
	RestoreNotOpenedFormat        = RestoreNotOpenedReason + ". The data from just before this restore is in backup %s"
	RestorePutBackNotOpenedFormat = "the restore did not complete. We put your data from before it back, but we could not open the database. Restore again from Backups. That data is in backup %s"
)

// openedFormat is the sentence for cause: unchecked, or notOpened where the database reads shut.
func openedFormat(cause error, unchecked, notOpened string) string {
	if errors.Is(cause, errNotLetIn) {
		return notOpened
	}
	return unchecked
}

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

// openingJob is the restore job in the opening record, and whether there is one.
func openingJob(rollbackLog string) (string, bool) {
	records := parseRollbackLog(rollbackLog)
	at := slices.IndexFunc(records, isOpeningRecord)
	if at < 0 {
		return "", false
	}
	return records[at].ForFailure, true
}

// withOpeningBy is rollbackLog saying job goes on to open its database.
func withOpeningBy(rollbackLog, job string) (string, error) {
	records := slices.DeleteFunc(parseRollbackLog(rollbackLog), isOpeningRecord)
	return encodeRecords(append(records, provisioner.CleanupResult{Name: openingRecord, OK: true, ForFailure: job}))
}

// restoreFinished names the record of a restore job whose database the project has run on, and since when. A
// restore to a time reads it (EXC-1388): it stays through later restores, the newest restoreCopiesKept of them.
const restoreFinished = "restore-finished"

func isFinishedRecord(r provisioner.CleanupResult) bool { return r.Name == restoreFinished }

// finishedOn names the record beside it of what the project ran on: an older server reads everything after the job
// in a finished record as its time. It writes none, and keeps what it does not know.
const finishedOn = "restore-finished-on"

// What the project ran on.
const (
	finishedRestored = "restored"
	finishedPutBack  = "put-back"
)

// withRunning is rollbackLog of a project that runs again: what was opening is now recorded as finished at at.
func withRunning(rollbackLog string, at time.Time) (string, error) {
	job, opening := openingJob(rollbackLog)
	by, how := openedAs(rollbackLog)
	if how != "" {
		job = by
	}
	if _, recorded := finishedRestores(rollbackLog)[job]; recorded {
		job = ""
	}
	if !opening && (how == "" || job == "") {
		return rollbackLog, nil
	}
	records := slices.DeleteFunc(parseRollbackLog(rollbackLog), isOpeningRecord)
	if job != "" {
		records = append(records, provisioner.CleanupResult{Name: restoreFinished, OK: true,
			ForFailure: job + " " + at.UTC().Format(time.RFC3339)})
		if how != "" {
			records = append(records, provisioner.CleanupResult{Name: finishedOn, OK: true, ForFailure: job + " " + how})
		}
	}
	for spare := len(finishedRestores(rollbackLog)) + 1 - restoreCopiesKept; job != "" && spare > 0; spare-- {
		oldest := slices.IndexFunc(records, isFinishedRecord)
		records = slices.Delete(records, oldest, oldest+1)
	}
	records = withoutStrayFinishedOn(records)
	return encodeRecords(records)
}

// finishedRestores is when the project first ran on the database of each job recorded.
func finishedRestores(rollbackLog string) map[string]time.Time {
	finished := map[string]time.Time{}
	for _, record := range parseRollbackLog(rollbackLog) {
		fields := strings.Fields(record.ForFailure)
		if !isFinishedRecord(record) || len(fields) < 2 {
			continue
		}
		if at, err := time.Parse(time.RFC3339, fields[1]); err == nil {
			finished[fields[0]] = at
		}
	}
	return finished
}

// finishedAs is what the project ran on for job, "" where nothing says.
func finishedAs(rollbackLog, job string) string {
	for _, record := range parseRollbackLog(rollbackLog) {
		if of, how, _ := strings.Cut(record.ForFailure, " "); record.Name == finishedOn && of == job {
			return how
		}
	}
	return ""
}

// withoutStrayFinishedOn drops what is said beside a finished record that is gone.
func withoutStrayFinishedOn(records []provisioner.CleanupResult) []provisioner.CleanupResult {
	finished := map[string]bool{}
	for _, record := range records {
		if job, _, _ := strings.Cut(record.ForFailure, " "); isFinishedRecord(record) {
			finished[job] = true
		}
	}
	return slices.DeleteFunc(records, func(r provisioner.CleanupResult) bool {
		job, _, _ := strings.Cut(r.ForFailure, " ")
		return r.Name == finishedOn && !finished[job]
	})
}

// openedAs is the job that opened the database that stands, and as what; both "" where none is on record.
func openedAs(rollbackLog string) (job, how string) {
	value, recorded := openedByRecord(rollbackLog)
	if !recorded || value == nothingOpened {
		return "", ""
	}
	if job, putBack := strings.CutSuffix(value, putBackMark); putBack {
		return job, finishedPutBack
	}
	return value, finishedRestored
}

// recordOpening records the run's job as opening. A MySQL restore to a time asks nothing about earlier
// restores, so its opening record names no job; the record of who opened does.
func (r *InPlaceRestore) recordOpening(ctx context.Context, inst *domain.DatabaseInstance, putBack bool) error {
	job := openingJobOf(ctx, inst)
	by := restoreJobOf(ctx)
	if putBack {
		by += putBackMark
	}
	change := func(rollbackLog string) (string, error) {
		opening, err := withOpeningBy(rollbackLog, job)
		if err != nil {
			return "", err
		}
		return withOpenedRecord(opening, by)
	}
	return r.retried(inst.ProjectID, func() error { return r.recordOnProject(inst, change) })
}

func openingJobOf(ctx context.Context, inst *domain.DatabaseInstance) string {
	if inst.DBType == domain.MySQL {
		return ""
	}
	return restoreJobOf(ctx)
}

// openReplaced lets customers in and proves the database. Where the cluster can finish that later, the record
// is written first and a failure once it is open is errOpenedUnfinished.
func (r *InPlaceRestore) openReplaced(ctx context.Context, cluster InPlaceCluster, inst *domain.DatabaseInstance,
	putBack bool) error {
	_, finishes := cluster.(openingFinisher)
	if finishes {
		if err := r.recordBeforeOpening(ctx, inst, putBack); err != nil {
			return err
		}
	} else if err := r.recordOpenedBy(ctx, inst, putBack); err != nil {
		// Nothing checks this database later, so it is opened all the same.
		log.Printf(restoreLogLine, inst.ProjectID, err)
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
func (r *InPlaceRestore) recordBeforeOpening(ctx context.Context, inst *domain.DatabaseInstance, putBack bool) error {
	err := r.recordOpening(ctx, inst, putBack)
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
	if !openingMayHaveHappened(inst) {
		if err := r.recordOpening(ctx, inst, true); err != nil {
			log.Printf(restoreLogLine, inst.ProjectID, err)
		}
	}
	reason := openedFormat(cause, RestoreOpenedUncheckedReason, RestoreNotOpenedReason)
	if strings.HasPrefix(format, putBackSentenceStart) && safety != nil {
		// What was put back is this copy; an earlier one says nothing of the database that stands.
		reason = fmt.Sprintf(format, safety.id)
	} else {
		newest := ""
		if safety != nil {
			newest = safety.id
		}
		reason = namingCopies(firstNamedBackup(inst.FailureReason), newest, reason, format)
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
		} else {
			s.sayShutAfterAll(inst)
		}
		return
	}
	s.startFinished(ctx, inst, finisher)
}

// sayShutAfterAll takes back that a database may be in use once it reads shut: a restore is then the way on.
func (s *ProvisioningService) sayShutAfterAll(inst *domain.DatabaseInstance) {
	if !strings.HasPrefix(inst.FailureReason, RestoreOpeningUnknownReason) {
		return
	}
	inst.FailureReason = shutAfterAllReason(inst)
	if err := s.store.UpdateRestoreRun(inst, domain.RestoreStepRestoreStopped, inst.RollbackLog); err != nil {
		log.Printf("ERROR: finish the restore of %s: say its database is shut: %v", inst.ProjectID, err)
	}
}

func (s *ProvisioningService) startFinished(ctx context.Context, inst *domain.DatabaseInstance, finisher *restoreFinisher) {
	before := inst.RollbackLog
	records, err := withRunning(before, time.Now())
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
