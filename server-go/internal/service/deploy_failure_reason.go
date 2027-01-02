package service

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"log"
	"regexp"
	"strings"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/appregistry"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/orgguard"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/storagebudget"
	"github.com/excalibase/provisioning-poc/internal/trust"
)

// deployFailureSentences are what a customer reads of a rollout that failed in the cluster: one of our own
// sentences by the kind of failure, never the cluster's words (EXC-1070; lead decision, 22 Dec).
var deployFailureSentences = map[domain.FailureKind]string{
	domain.FailureOutOfMemory: "Your app did not start: it ran out of memory. Raise its memory or reduce what it loads.",
	domain.FailureImage:       "Your app did not start: its image could not be pulled. Check the image name and that it is public.",
	domain.FailureCrashing:    "Your app did not start: it keeps crashing. Check its logs.",
	domain.FailureStorage:     "Your app did not start: its disk could not be attached. Please try again, or contact support.",
	domain.FailureNoCapacity:  domain.MsgNoRoomYet,
	domain.FailureTimeout:     "Your app did not become ready in time. Check its logs, or try again.",
}

const (
	didNotStart    = "Your app did not start: "
	diskNotReady   = "the app's disk could not be prepared. Try the deploy again, or contact support"
	pullCredUnread = "the pull credential for the image's registry could not be read. Try again, or save it again"
)

// said is a reason this package words itself, for the customer.
type said string

func (s said) Error() string { return string(s) }

// CustomerSentence is what the customer reads of this refusal.
func (s said) CustomerSentence() string { return string(s) }

// refusalSentences are the refusals that are one sentence: the customer reads that sentence, never the text
// of what wraps or joins it. A refusal with a name or a figure in it is worded by the code that refuses
// (domain.Refuse) and needs no entry here.
var refusalSentences = []error{
	// The plan, the budget and the disk.
	ErrAppOverPlan, ErrAppDiskUsageAbovePlan, apphost.ErrDiskAbovePlan, ErrAppDiskBelowUsage, apphost.ErrInvalidDisk,
	ErrAppHasNoDisk, ErrAppDiskLowerNeedsStop, ErrAppDiskDeleteUnconfirmed, k8s.ErrAppDiskNotExpandable, k8s.ErrNoVolumeRoom,
	k8s.ErrAppDiskUsageUnavailable, k8s.ErrAppDiskBusy, apphost.ErrPreviewsRemain,
	storagebudget.ErrExceeded, storagebudget.ErrBudgetBusy, storagebudget.ErrCountFailed,
	// The account.
	orgguard.ErrOrgSuspended, orgguard.ErrCheckUnavailable, trust.ErrCheckUnavailable, ErrOrgTierUnresolved,
	// Room in the cluster.
	ErrAppCapacity, ErrNoPodSlots, ErrAppNoSandboxNode,
	// The state of the app; ErrProjectOperationRunning wraps ErrProjectBusy, so it comes first.
	ErrProjectOperationRunning, storage.ErrProjectBusy, apphost.ErrAppBusy, apphost.ErrAppStatusConflict,
	apphost.ErrAppVersionConflict, k8s.ErrAppNotDeployed, k8s.ErrAppNotPaused, k8s.ErrAppPodsRemain,
	k8s.ErrAppImageUnreadable, k8s.ErrCanaryRunning, ErrCanaryNotRunning, ErrCanaryOff, errGreenWithDisk,
	// A switch back.
	ErrSwitchBackNoStandby, ErrSwitchBackExpired, ErrSwitchBackDeployRunning, ErrSwitchBackShapeDiffers,
	ErrSwitchBackInvalid, ErrSwitchBackTooOften, ErrSwitchBackRestartRefused, ErrSwitchBackRouteNotWritten,
	// What the deploy asked for.
	appregistry.ErrInternalImage, apphost.ErrLocalRegistryNeedsDigest, ErrRollbackImageRemoved, errPullAuthChanged,
	errNoAppNamespace, ErrServingUnread, apphost.ErrNoRoute, apphost.ErrSharedReferenceInvalid, k8s.ErrUnsupportedWorkload,
}

// healthCheckSentence is the platform's own answer to a health check the app refuses (EXC-651).
var healthCheckSentence = regexp.MustCompile(
	`HealthCheckRejected: (the health check GET /\S{0,500} on port \S{1,20} answered HTTP \d{3} [^\n]{1,300}fix healthCheckPath or serve it)`)

// customerReason is the one way a failure's words reach a customer: a deploy, a prepared switch, a restore, a
// health wait, a resume. Anything our own code did not write for them is replaced by a sentence with a
// reference; the caller logs the raw text. ownImage is an image the platform built.
func customerReason(ref string, err error, ownImage bool, namespaces ...string) string {
	var unread *imageUnreadError
	if errors.As(err, &unread) {
		return unread.sentence()
	}
	if errors.Is(err, k8s.ErrPrepareSwitch) || errors.Is(err, k8s.ErrAppImagePull) {
		return imageSentence(ownImage)
	}
	var silent *k8s.PortSilentError
	if errors.As(err, &silent) {
		return apphost.PortFailure(silent.Port, silent.ImagePorts)
	}
	if errors.Is(err, k8s.ErrAppRollout) {
		return rolloutReason(ref, err.Error(), ownImage, namespaces)
	}
	if noNetworkPolicies(err.Error()) {
		return domain.MsgNoNetworkPolicies
	}
	if words, ok := CustomerWords(err); ok {
		return domain.ScrubClusterText(words, namespaces...)
	}
	if errors.Is(err, k8s.ErrAppDiskJob) {
		return didNotStart + diskNotReady + " " + refOf(ref) + "."
	}
	return unknownFailure(ref)
}

// noNetworkPolicies is a cluster without the network policy an app is fenced with.
func noNetworkPolicies(raw string) bool {
	lower := strings.ToLower(raw)
	return strings.Contains(lower, "cilium") &&
		(strings.Contains(lower, "no matches for kind") || strings.Contains(lower, "could not find the requested resource"))
}

func unknownFailure(ref string) string {
	return "Your app did not start. Check its logs, or contact support " + refOf(ref) + "."
}

func imageSentence(ownImage bool) string {
	if ownImage {
		return ownImageNotPulled
	}
	return deployFailureSentences[domain.FailureImage]
}

// rolloutReason words what the cluster, or a single host, said of copies that did not get ready.
func rolloutReason(ref, raw string, ownImage bool, namespaces []string) string {
	if found := healthCheckSentence.FindStringSubmatch(raw); found != nil {
		return didNotStart + domain.ScrubClusterText(found[1], namespaces...)
	}
	kind := domain.ClassifyFailure(raw)
	if strings.Contains(raw, " keeps exiting (restarted ") {
		kind = domain.FailureCrashing
	}
	if kind == domain.FailureImage {
		return imageSentence(ownImage)
	}
	if sentence, ok := deployFailureSentences[kind]; ok {
		return sentence
	}
	return unknownFailure(ref)
}

// customerWords is what a refusal of our own says to the customer. It never returns the text of err itself,
// so nothing joined or wrapped to a refusal reaches them.
func CustomerWords(err error) (string, bool) {
	var worded interface{ CustomerSentence() string }
	if errors.As(err, &worded) {
		return worded.CustomerSentence(), true
	}
	for _, refusal := range refusalSentences {
		if errors.Is(err, refusal) {
			return refusal.Error(), true
		}
	}
	if errors.Is(err, storage.ErrPoolBusy) {
		return domain.MsgPlatformBusy, true
	}
	if errors.Is(err, storage.ErrReadFailed) {
		return domain.MsgNotJudged, true
	}
	if strings.HasPrefix(err.Error(), "read the pull credential for ") {
		return pullCredUnread, true
	}
	return "", false
}

// refOf is the reference as a log line carries it, beside what failed.
func refOf(id string) string { return "(ref " + deployRef(id) + ")" }

// deployFailureReason is customerReason for a failed deploy; the raw text is in the log under the reference.
func deployFailureReason(deployID string, err error, namespaces ...string) string {
	log.Printf("deploy %s %s failed: %v", deployID, refOf(deployID), err)
	return customerReason(deployID, err, false, namespaces...)
}

// failureReason is deployFailureReason for one of this service's deploys, which knows whether the platform
// built the image: the customer chose no name for it and cannot make it public (EXC-1386).
func (s *AppDeployService) failureReason(deploy *apphost.Deploy, err error, namespace string) string {
	log.Printf("deploy %s %s failed: %v", deploy.ID, refOf(deploy.ID), err)
	return withLogHint(deploy, err, customerReason(deploy.ID, err, s.internal.Names(deploy.Config.Image), namespace))
}

// withLogHint adds what the log of the new copies points at, where the copies ran and did not get ready. Out of memory,
// an image or a disk is a known reason and stays alone.
func withLogHint(deploy *apphost.Deploy, err error, reason string) string {
	if !errors.Is(err, k8s.ErrAppRollout) || deploy.Spec.Report == nil {
		return reason
	}
	var silent *k8s.PortSilentError
	if !errors.As(err, &silent) && reason != deployFailureSentences[domain.FailureCrashing] && reason != deployFailureSentences[domain.FailureTimeout] {
		return reason
	}
	if hint := apphost.LogHint(deploy.Spec.Report.LogTail); hint != "" {
		return reason + " " + hint
	}
	return reason
}

// restoreWhy is customerReason as the end of a sentence about the version put back.
func (s *AppDeployService) restoreWhy(deploy, previous *apphost.Deploy, err error, namespace string) string {
	var unread *imageUnreadError
	if errors.As(err, &unread) {
		return unread.why() // the customer reads no registry name (EXC-1386)
	}
	reason := customerReason(deploy.ID, err, s.internal.Names(previous.Config.Image), namespace)
	reason = strings.TrimPrefix(reason, didNotStart)
	return strings.TrimPrefix(reason, "Your app did not start. ")
}

// deployRef is the short reference a customer quotes to support; the failure's log line carries it.
func deployRef(deployID string) string {
	sum := sha256.Sum256([]byte(deployID))
	return hex.EncodeToString(sum[:3])
}
