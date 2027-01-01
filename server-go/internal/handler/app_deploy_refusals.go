package handler

import (
	"errors"
	"log"
	"net/http"

	"github.com/excalibase/provisioning-poc/internal/abuse"
	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/appregistry"
	"github.com/excalibase/provisioning-poc/internal/imagedigest"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/storagebudget"
)

// registryRetryAfter is how long a caller waits when the registry rate limits us.
const registryRetryAfter = "60"

// writeAppDeployRefusal answers the refusals the deploy path makes (plan, capacity, registry, image, storage budget)
// and reports whether it did; the caller decides what an error it does not know is. Every route that starts a deploy
// shares it, so the same refusal is the same status wherever it comes from.
func writeAppDeployRefusal(w http.ResponseWriter, err error) bool {
	if writeIfPoolBusy(w, err) {
		return true
	}
	switch {
	case isStartRefusal(err):
		writeStartRefusal(w, err)
	case errors.Is(err, abuse.ErrProxyApp), errors.Is(err, abuse.ErrBlockedRegistry):
		httpError(w, err.Error(), http.StatusForbidden)
	case errors.Is(err, apphost.ErrInvalidImage), errors.Is(err, appregistry.ErrInternalImage), errors.Is(err, abuse.ErrEnvLoadsCode):
		httpError(w, err.Error(), http.StatusBadRequest)
	case errors.Is(err, imagedigest.ErrNotPublic):
		httpError(w, err.Error()+"; push the image to a public registry, or set it as the app's image and deploy with no image, which runs it as the node pulls it, without a pinned digest (an unpinned deploy is refused too)", http.StatusUnprocessableEntity)
	case errors.Is(err, imagedigest.ErrNotFound), errors.Is(err, imagedigest.ErrDenied), errors.Is(err, imagedigest.ErrNoSuchRegistry),
		errors.Is(err, apphost.ErrLocalRegistryNeedsDigest), errors.Is(err, service.ErrRollbackImageRemoved):
		httpError(w, err.Error(), http.StatusUnprocessableEntity)
	case errors.Is(err, imagedigest.ErrRateLimited):
		w.Header().Set(headerRetryAfter, registryRetryAfter)
		httpError(w, err.Error(), http.StatusServiceUnavailable)
	case errors.Is(err, imagedigest.ErrUnavailable):
		writePublicError(w, err, outsideFailed(w))
	case errors.Is(err, apphost.ErrAppVersionConflict):
		writeRefusal(w, err, http.StatusConflict, "")
	case errors.Is(err, apphost.ErrAppNotFound), errors.Is(err, apphost.ErrDeployNotFound):
		httpError(w, errNotFound, http.StatusNotFound)
	case errors.Is(err, apphost.ErrAppStatusConflict), errors.Is(err, apphost.ErrAppBusy),
		errors.Is(err, storage.ErrProjectBusy),
		errors.Is(err, k8s.ErrAppNotDeployed), errors.Is(err, k8s.ErrAppNotPaused), errors.Is(err, k8s.ErrAppImageUnreadable):
		writeRefusal(w, err, http.StatusConflict, "")
	case errors.Is(err, apphost.ErrPreviewsRemain):
		writeRefusal(w, err, http.StatusConflict, "; delete again to finish")
	case errors.Is(err, k8s.ErrAppPodsRemain):
		// The error names the copies; the caller reads only that some still run (EXC-1386).
		log.Printf("app copies did not stop: %s", safeLog(err.Error()))
		httpError(w, k8s.ErrAppPodsRemain.Error()+"; retry to finish", outsideFailed(w))
	case errors.Is(err, k8s.ErrAppRollout):
		writePublicError(w, err, outsideFailed(w))
	case errors.Is(err, service.ErrAppOverPlan), errors.Is(err, service.ErrAppDiskDeleteUnconfirmed),
		errors.Is(err, service.ErrAppDiskUsageAbovePlan), errors.Is(err, apphost.ErrDiskAbovePlan),
		errors.Is(err, storagebudget.ErrExceeded):
		writeRefusal(w, err, http.StatusConflict, "")
	case errors.Is(err, k8s.ErrAppDiskJob):
		writePublicError(w, err, outsideFailed(w))
	case errors.Is(err, service.ErrOrgTierUnresolved):
		httpError(w, service.ErrOrgTierUnresolved.Error(), http.StatusInternalServerError)
	case errors.Is(err, service.ErrAppCapacity):
		httpError(w, service.ErrAppCapacity.Error(), http.StatusServiceUnavailable)
	case errors.Is(err, service.ErrServingUnread):
		writeRefusal(w, err, http.StatusServiceUnavailable, "")
	case errors.Is(err, service.ErrNoPodSlots):
		httpError(w, service.ErrNoPodSlots.Error(), http.StatusServiceUnavailable)
	case errors.Is(err, service.ErrAppNoSandboxNode):
		httpError(w, service.ErrAppNoSandboxNode.Error(), http.StatusServiceUnavailable)
	default:
		return false
	}
	return true
}

// writeRefusal answers a refusal in the words that are stored as its reason (service.CustomerWords); what
// wraps or joins it goes to the log under the reference the answer carries (EXC-1386).
func writeRefusal(w http.ResponseWriter, err error, status int, next string) {
	words, ok := service.CustomerWords(err)
	if !ok {
		writePublicError(w, err, status)
		return
	}
	if words != err.Error() {
		ref := errorRef()
		w.Header().Set(errorRefHeader, ref)
		log.Printf("refused: ref %s: answered %d: %s", ref, status, safeLog(logDetail(err)))
	}
	httpError(w, words+next, status)
}
