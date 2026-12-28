package service

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"log"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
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

// deployFailureReason is what a customer reads of a failed deploy. A rollout the cluster failed is one of the
// sentences above, or for a cause no rule knows a plain sentence with a reference that finds the log line; what
// the app's own deploy steps said (its command, its plan limits) and our own refusals keep their words, scrubbed
// of the cluster's names. The raw text is in the log under the deploy's id.
func deployFailureReason(deployID string, err error, namespaces ...string) string {
	log.Printf("deploy %s failed: %v", deployID, err)
	var unread *imageUnreadError
	if errors.As(err, &unread) {
		return unread.sentence()
	}
	if !errors.Is(err, k8s.ErrAppRollout) {
		return domain.ScrubClusterText(err.Error(), namespaces...)
	}
	kind := domain.ClassifyFailure(err.Error())
	if sentence, ok := deployFailureSentences[kind]; ok {
		return sentence
	}
	return "Your app did not start. Check its logs, or contact support (ref " + deployRef(deployID) + ")."
}

// failureReason is deployFailureReason for one of this service's deploys. The customer chose no name for an
// image the platform built and cannot make it public, so a refused pull of one asks for neither (EXC-1386).
func (s *AppDeployService) failureReason(deploy *apphost.Deploy, err error, namespace string) string {
	reason := deployFailureReason(deploy.ID, err, namespace)
	if reason == deployFailureSentences[domain.FailureImage] && s.internal.Names(deploy.Config.Image) {
		return ownImageNotPulled
	}
	return reason
}

// deployRef is the short reference a customer quotes to support; the log line "deploy <id> failed" has the id.
func deployRef(deployID string) string {
	sum := sha256.Sum256([]byte(deployID))
	return hex.EncodeToString(sum[:3])
}
