package handler

import (
	"errors"
	"io"
	"log"
	"math"
	"net/http"
	"strconv"
	"strings"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/routepolicy"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/go-chi/chi/v5"
)

// retryBodyLimit bounds the body a retry reads, which only has to be empty.
const retryBodyLimit = 1 << 10

// errRetryTakesNoSettings answers a body that names anything.
const errRetryTakesNoSettings = "retrying takes no settings: the database is built again from what the project recorded"

// errRetrySignIn answers a retry that carries no signed-in caller.
const errRetrySignIn = "authentication required"

// errRetryFailed is all a caller hears of a failure that is ours.
const errRetryFailed = "the database could not be built again"

// RetryFailed builds the database of a failed project again (EXC-762). It
// takes no settings: the project's recorded choices are the request, so a
// caller cannot widen them. The owner password of the new database is shown
// once, as at creation. A caller that prefers not to wait (RFC 7240, Studio)
// is answered 202 once the project is PROVISIONING.
func (h *ProvisioningHandler) RetryFailed(w http.ResponseWriter, r *http.Request) {
	if !requireNoRetrySettings(w, r) {
		return
	}
	user := auth.GetUser(r.Context())
	if user == nil {
		httpError(w, errRetrySignIn, http.StatusUnauthorized)
		return
	}
	var chosen domain.ProvisioningRequest
	if !h.settleOwnerPassword(w, &chosen) {
		return
	}
	projectID := chi.URLParam(r, routepolicy.ParamProject)
	if !h.allowCreateFor(w, r, projectID) {
		return
	}
	if prefersRespondAsync(r) {
		resp, err := h.svc.RetryFailedProjectInBackground(r.Context(), projectID, user.ID, chosen.OwnerPassword)
		if err != nil {
			writeRetryError(w, projectID, err)
			return
		}
		writeJSONStatus(w, http.StatusAccepted, shownOnce(r.Context(), resp, chosen.OwnerPassword))
		return
	}
	resp, err := h.svc.RetryFailedProject(r.Context(), projectID, user.ID, chosen.OwnerPassword)
	if err != nil {
		writeRetryError(w, projectID, err)
		return
	}
	// A build that failed made no database: the new password protects nothing and is not shown.
	if resp != nil && resp.NoDatabase {
		chosen.OwnerPassword = ""
	}
	writeJSON(w, shownOnce(r.Context(), resp, chosen.OwnerPassword))
}

// requireNoRetrySettings accepts an empty body or an empty object, and answers 400 itself.
func requireNoRetrySettings(w http.ResponseWriter, r *http.Request) bool {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, retryBodyLimit))
	if err != nil || (len(strings.TrimSpace(string(body))) > 0 && strings.Join(strings.Fields(string(body)), "") != "{}") {
		httpError(w, errRetryTakesNoSettings, http.StatusBadRequest)
		return false
	}
	return true
}

// retryRefusals are the refusals a retry answers 409 with their own plain words.
var retryRefusals = []error{
	service.ErrProjectNotFailed, service.ErrRetryNotRecoverable, service.ErrRetryWrongMode,
	service.ErrRetryCleanupPending, service.ErrRetryBackupsPending,
}

func writeRetryError(w http.ResponseWriter, projectID string, err error) {
	var limit *service.RetryLimitError
	if errors.As(err, &limit) {
		wait := int(math.Ceil(limit.Wait.Seconds()))
		w.Header().Set(headerRetryAfter, strconv.Itoa(max(wait, 1)))
		httpError(w, limit.Error(), http.StatusTooManyRequests)
		return
	}
	for _, refusal := range retryRefusals {
		if errors.Is(err, refusal) {
			httpError(w, refusal.Error(), http.StatusConflict)
			return
		}
	}
	switch {
	case writeIfPoolBusy(w, err):
	case errors.Is(err, service.ErrProjectNotFound), errors.Is(err, storage.ErrProjectNotFound):
		httpError(w, service.ErrProjectNotFound.Error(), http.StatusNotFound)
	case errors.Is(err, service.ErrRetryUnavailable):
		httpError(w, service.ErrRetryUnavailable.Error(), http.StatusServiceUnavailable)
	case errors.Is(err, service.ErrDatabaseRequestInvalid):
		httpError(w, safeError(err), http.StatusBadRequest)
	case unsettledOr(err, 0) != 0, errors.Is(err, storage.ErrProjectDeleting):
		httpError(w, safeError(err), http.StatusConflict)
	case writeProjectCreationError(w, err):
	default:
		log.Printf("ERROR: retry failed project %s: %v", projectID, err)
		httpError(w, errRetryFailed, http.StatusInternalServerError)
	}
}
