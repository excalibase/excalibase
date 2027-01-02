package handler

import (
	"context"
	"regexp"
	"strings"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/service"
)

// customerSafeFailures are stored reasons that are our own sentences and name
// nothing of the cluster. A customer reads these as failureMessage; any other
// stored text is withheld and shown as its kind.
var customerSafeFailures = []string{
	service.ErrPauseBackupNotCompleted.Error(),
	service.ErrPauseNotObserved.Error(),
	service.ErrResumeNotObserved.Error(),
	service.ErrPauseRetrying.Error(),
	service.ErrResumeRetrying.Error(),
	domain.ErrDatabaseDataGone.Error(),
	service.AddInterruptedReason,
	service.CreateInterruptedReason,
	service.InPlaceInterruptedReason,
	service.InPlaceInterruptedReasonBefore,
	service.RestoreUnverified,
	service.RestoreUncopied,
	service.RestoreUncopiedBefore,
	service.RestoreWritesStillStopped,
	service.RestoreOpenedUncheckedReason,
	service.RestoreOpenedUncheckedReasonBefore,
	service.RestoreOpeningUnknownReason,
	service.RestoreNotOpenedReason,
	service.RestoreInterruptedReason,
	service.HeldRestoreInterruptedReason,
	service.HeldRestoreInterruptedReasonBefore,
	service.HeldRestoreNoSpaceReason,
	service.HeldRestoreFailedReason,
	service.ReplicaInterruptedReason,
	service.DeletionContinuesNotice,
	service.DeletionWaitsForBackup,
	service.DeletionRetriesBackup,
	service.DeletionDroppedReason,
	service.LastBackupSentences()[0],
	service.LastBackupSentences()[1],
	service.LastBackupSentences()[2],
	service.LastBackupSentences()[3],
	service.LastBackupSentences()[4],
	service.LastBackupSentences()[5],
	domain.MsgNoRoomForDatabase,
	domain.MsgSpaceUncheckedForDatabase,
	domain.MsgNoRoomForAddedDatabase,
	domain.MsgSpaceUncheckedForAddedDatabase,
}

// backupIDPattern is what a backup id looks like inside an in-place restore
// sentence; anything else after the sentence's words makes it not ours.
const backupIDPattern = `[A-Za-z0-9._:-]+`

// customerSafeFailurePatterns match the in-place restore's own sentences
// exactly, with only a backup id free. A sentence with anything appended, such
// as the cause InPlaceRestoreError.Error() adds, matches none of them.
var customerSafeFailurePatterns = []*regexp.Regexp{
	exactSentence(service.RestoreStoppedReason),
	exactSentence(service.RestoreFirewallDownFormat),
	exactSentence(service.RestoreNotPutBackFormat),
	exactSentence(service.RestorePutBackFormat),
	exactSentence(service.RestorePointNotFoundFormat),
	exactSentence(service.RestoreReplayStalledFormat),
	exactSentence(service.RestoreOnceEventFormat),
	exactSentence(service.RestoreUnfinishedFormat),
	exactSentence(service.RestoreOpenedUncheckedFormat),
	exactSentence(service.RestorePutBackUncheckedFormat),
	exactSentence(service.RestoreOpenedUncheckedFormatBefore),
	exactSentence(service.RestorePutBackUncheckedBefore),
	exactSentence(service.RestoreOpeningUnknownFormat),
	exactSentence(service.RestoreNotOpenedFormat),
	exactSentence(service.RestorePutBackNotOpenedFormat),
	exactSentence(service.RestorePutBackFormatBefore),
	exactSentence(service.RestoreHeldFormat),
	exactSentence(service.MySQLUpgradeUnfinishedFormat),
	exactSentence(service.RestoreKeptFormat),
	backupTimeSentence(service.LastBackupOldFormat),
	backupTimeSentence(service.KeptOldFormat),
}

// backupTimeSentence anchors a sentence that names the newest backup, with only its time free.
func backupTimeSentence(format string) *regexp.Regexp {
	return regexp.MustCompile(`^` + strings.Replace(regexp.QuoteMeta(format), "%s",
		`\d{4}-\d{2}-\d{2} \d{2}:\d{2} UTC`, 1) + `$`)
}

// alsoCopiedPattern splits what a failed retry added from the sentence before it.
var alsoCopiedPattern = regexp.MustCompile(`^(.+)` + strings.Replace(regexp.QuoteMeta(service.RestoreAlsoCopiedFormat), "%s", backupIDPattern, 1) + `$`)

// checkedCopyPattern splits what a rollback added about the database it removed.
var checkedCopyPattern = regexp.MustCompile(`^(.+)` + strings.Replace(regexp.QuoteMeta(service.RestoreCheckedCopyFormat), "%s", backupIDPattern, 1) + `$`)

// laterRowsPattern splits what an interrupted restore says of newer rows from the sentence before it.
var laterRowsPattern = regexp.MustCompile(`^(.+)` + regexp.QuoteMeta(service.RestoreLaterRowsReason) + `$`)

// exactSentence anchors format, with each %s as a backup id or a time.
func exactSentence(format string) *regexp.Regexp {
	quoted := regexp.QuoteMeta(format)
	return regexp.MustCompile(`^` + strings.ReplaceAll(quoted, "%s", backupIDPattern) + `$`)
}

// publicFailureMessage is text when it is one of our own sentences, else "", naming a backup as a customer does.
func publicFailureMessage(text string) string {
	return domain.ShownBackupID(ownSentence(text))
}

// ownSentence is text when it is one of our own sentences, else "".
func ownSentence(text string) string {
	for _, added := range []*regexp.Regexp{alsoCopiedPattern, checkedCopyPattern, laterRowsPattern} {
		also := added.FindStringSubmatch(text)
		if also == nil {
			continue
		}
		if ownSentence(also[1]) == "" {
			return ""
		}
		return text
	}
	if before, named := service.WithoutEventReason(text); named {
		// A sentence of ours without a full stop got one before the event's.
		if ownSentence(before) == "" && ownSentence(strings.TrimSuffix(before, ".")) == "" {
			return ""
		}
		return text
	}
	for _, why := range domain.DatabaseStartFailures {
		if text == why.Error() {
			return text
		}
	}
	for _, sentence := range customerSafeFailures {
		if text == sentence {
			return text
		}
	}
	for _, pattern := range customerSafeFailurePatterns {
		if pattern.MatchString(text) {
			return text
		}
	}
	return ""
}

// failureView is a stored provisioning failure as one caller reads it.
type failureView struct {
	Kind        domain.FailureKind
	Message     string
	Reason      string
	RollbackLog string
}

// failureForCaller is the one place a stored provisioning failure becomes
// what a caller reads (EXC-869). Everyone gets the plain kind and, for our own
// sentences, the message; the raw text and rollback log, which name pods,
// volumes and namespaces, go only to platform admins and operators. Every
// answer that carries them calls this.
func failureForCaller(ctx context.Context, reason, rollbackLog string) failureView {
	view := failureView{Kind: domain.ClassifyFailure(reason), Message: publicFailureMessage(reason)}
	if user := auth.GetUser(ctx); user != nil && auth.SeesRawProvisioningText(user.Role) {
		view.Reason, view.RollbackLog = reason, rollbackLog
	}
	return view
}

// stepCode is a step a client turns into words. Every other step is the platform's own name for its work.
var stepCode = regexp.MustCompile(`^[A-Z][A-Z0-9_]*$`)

// customerStep is a stored step as a customer reads it: its code, or nothing (EXC-1070).
func customerStep(step string) string {
	if stepCode.MatchString(step) {
		return step
	}
	return ""
}

// failedStepForCaller is the failed step of a create answer: platform staff read it, a customer only a code.
func failedStepForCaller(ctx context.Context, step, namespace string) string {
	if user := auth.GetUser(ctx); user != nil && auth.SeesRawProvisioningText(user.Role) {
		return domain.ScrubClusterText(step, namespace)
	}
	return customerStep(step)
}

// deletionStopped is what a customer reads of a teardown that stopped; the
// cause names buckets and keys, and stays in the log and with platform staff.
const deletionStopped = "the deletion did not complete; delete it again, and if it keeps failing tell us"

// deletionErrorForCaller is a stopped teardown's error as the caller reads it.
func deletionErrorForCaller(ctx context.Context, raw, namespace string) string {
	if raw == "" {
		return ""
	}
	if user := auth.GetUser(ctx); user != nil && auth.SeesRawProvisioningText(user.Role) {
		return domain.ScrubClusterText(raw, namespace)
	}
	if sentence := heldDiskRefusedPattern.FindString(raw); sentence != "" {
		return sentence
	}
	return deletionStopped
}

// heldDiskRefusedPattern finds our own sentence for a copy of an app's disk the cluster would not start, with only its
// kind free; it is the one cause of a stopped deletion a customer reads.
var heldDiskRefusedPattern = regexp.MustCompile(strings.Replace(regexp.QuoteMeta(service.HeldDiskRefusedFormat), "%s",
	"(?:"+strings.Join([]string{regexp.QuoteMeta(string(k8s.RefusedBySecurity)), regexp.QuoteMeta(string(k8s.RefusedByQuota)), regexp.QuoteMeta(string(k8s.RefusedOther))}, "|")+")", 1))
