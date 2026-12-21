package handler

import (
	"encoding/json"
	"errors"
	"github.com/excalibase/provisioning-poc/internal/authz"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/storagebudget"
	"github.com/excalibase/provisioning-poc/internal/warmpool"
	"log"
	"net/http"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	custommw "github.com/excalibase/provisioning-poc/internal/middleware"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/go-chi/chi/v5"
)

// errClusterChangeFailed is all a caller learns when a change fails on the
// platform's side; the cause is in the log.
const errClusterChangeFailed = "the change could not be applied; try again later"

// errClusterReadFailed is the same for a read, which changes nothing.
const errClusterReadFailed = "the cluster settings could not be read; try again later"

// GetClusterSettings answers the project's disk, size, plan and Postgres
// settings, and which settings may be tuned (EXC-492).
func (h *ProvisioningHandler) GetClusterSettings(w http.ResponseWriter, r *http.Request) {
	h.writeClusterSettings(w, r, chi.URLParam(r, "projectId"))
}

// ResizeStorage grows the project's disk. Body: {"size": "10Gi"}.
func (h *ProvisioningHandler) ResizeStorage(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Size string `json:"size"`
	}
	if !decodeStrict(w, r, &body) {
		return
	}
	projectID := chi.URLParam(r, "projectId")
	if err := h.svc.ResizeStorage(r.Context(), projectID, body.Size); err != nil {
		writeClusterChangeError(w, projectID, "disk resize", err)
		return
	}
	h.writeClusterSettings(w, r, projectID)
}

// SetCopies changes how many copies the database runs. Body: {"copies": 3}; a MySQL
// database grows only with "acceptWritePause": true (writes may stall, no way back).
// The answer is the cluster's settings, which show the copies once they run.
func (h *ProvisioningHandler) SetCopies(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Copies           *int `json:"copies"`
		AcceptWritePause bool `json:"acceptWritePause"`
	}
	if !decodeStrict(w, r, &body) {
		return
	}
	if body.Copies == nil {
		httpError(w, "copies is required", http.StatusBadRequest)
		return
	}
	projectID := chi.URLParam(r, "projectId")
	var options []service.CopiesOption
	if body.AcceptWritePause {
		options = append(options, service.AcceptWritePause)
	}
	if err := h.svc.SetCopies(r.Context(), projectID, *body.Copies, options...); err != nil {
		writeClusterChangeError(w, projectID, "copies change", err)
		return
	}
	h.writeClusterSettings(w, r, projectID)
}

// SetServerless makes the database serverless or always-on. Body: {"serverless": true}.
// The answer is the cluster's settings.
func (h *ProvisioningHandler) SetServerless(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Serverless *bool `json:"serverless"`
	}
	if !decodeStrict(w, r, &body) {
		return
	}
	if body.Serverless == nil {
		httpError(w, "serverless is required", http.StatusBadRequest)
		return
	}
	projectID := chi.URLParam(r, "projectId")
	if err := h.svc.SetServerless(r.Context(), projectID, *body.Serverless); err != nil {
		writeClusterChangeError(w, projectID, "serverless change", err)
		return
	}
	h.writeClusterSettings(w, r, projectID)
}

// ChangeTier moves the project onto its organization's plan. Body:
// {"tier": "STANDARD"} — the plan the caller expects the org to be on; any
// other is refused, because a project's tier follows its org (EXC-470).
func (h *ProvisioningHandler) ChangeTier(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Tier domain.TierType `json:"tier"`
	}
	if !decodeStrict(w, r, &body) {
		return
	}
	if !domain.IsValidTier(body.Tier) {
		httpError(w, "unknown tier", http.StatusBadRequest)
		return
	}
	projectID := chi.URLParam(r, "projectId")
	if err := h.svc.ApplyOrgTier(r.Context(), projectID, body.Tier); err != nil {
		writeClusterChangeError(w, projectID, "tier change", err)
		return
	}
	h.writeClusterSettings(w, r, projectID)
}

// TuneParameters sets the project's tunable Postgres settings to exactly the
// given set. Body: {"parameters": {"work_mem": "8MB"}}; {} clears them.
func (h *ProvisioningHandler) TuneParameters(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Parameters map[string]string `json:"parameters"`
	}
	if !decodeStrict(w, r, &body) {
		return
	}
	if body.Parameters == nil {
		httpError(w, "parameters is required; send {} to restore the defaults", http.StatusBadRequest)
		return
	}
	projectID := chi.URLParam(r, "projectId")
	if err := h.svc.TuneParameters(r.Context(), projectID, body.Parameters); err != nil {
		writeClusterChangeError(w, projectID, "parameter change", err)
		return
	}
	h.writeClusterSettings(w, r, projectID)
}

func (h *ProvisioningHandler) writeClusterSettings(w http.ResponseWriter, r *http.Request, projectID string) {
	settings, err := h.svc.ClusterSettings(r.Context(), projectID)
	if err != nil {
		writeClusterError(w, projectID, "cluster settings read", errClusterReadFailed, err)
		return
	}
	writeJSON(w, struct {
		*service.ClusterSettings
		CanChange bool `json:"canChange"`
	}{settings, custommw.ProjectAccessFromContext(r.Context()).May(authz.DatabaseSetParameters)})
}

func decodeStrict(w http.ResponseWriter, r *http.Request, into interface{}) bool {
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(into); err != nil {
		httpError(w, "invalid request body", http.StatusBadRequest)
		return false
	}
	return true
}

// writeClusterChangeError answers a refusal with its reason and a platform
// failure with nothing but that it failed.
func writeClusterChangeError(w http.ResponseWriter, projectID, what string, err error) {
	if writeIfPoolBusy(w, err) {
		return
	}
	writeClusterError(w, projectID, what, errClusterChangeFailed, err)
}

// writeClusterError is writeClusterChangeError with the words for a platform failure chosen by the caller.
func writeClusterError(w http.ResponseWriter, projectID, what, failed string, err error) {
	status := clusterChangeStatus(err)
	if status == http.StatusInternalServerError || status == http.StatusServiceUnavailable {
		log.Printf("ERROR: %s for project %s: %v", what, projectID, err)
		httpError(w, failed, status)
		return
	}
	if errors.Is(err, k8s.ErrVolumeExpansionUnsupported) {
		// Which volume and storage class are the platform's business.
		log.Printf("INFO: %s refused for project %s: %v", what, projectID, err)
		httpError(w, k8s.ErrVolumeExpansionUnsupported.Error()+" on this platform", status)
		return
	}
	httpError(w, safeError(err), status)
}

func clusterChangeStatus(err error) int {
	var nodes *service.NotEnoughNodesError
	switch {
	case errors.Is(err, service.ErrInvalidStorageSize), errors.Is(err, service.ErrStorageShrink), errors.Is(err, service.ErrInvalidCopies), errors.Is(err, service.ErrCopiesNotEnabled),
		errors.Is(err, config.ErrTenantParameter), errors.Is(err, service.ErrKubernetesOnly):
		return http.StatusBadRequest
	case isServerlessConflict(err):
		return http.StatusConflict
	case errors.Is(err, service.ErrServerlessPostgresOnly):
		return http.StatusBadRequest
	case errors.Is(err, k8s.ErrMySQLScaleDown), errors.Is(err, service.ErrNotForMySQL), errors.Is(err, service.ErrWritePauseNotAccepted), isCopiesConflict(err), isReaderLoginConflict(err):
		return http.StatusConflict
	case errors.Is(err, service.ErrStorageAbovePlan), errors.Is(err, service.ErrTierNotOrgPlan),
		errors.Is(err, service.ErrDiskAbovePlanMax), errors.Is(err, service.ErrTierParametersOutOfBounds),
		errors.Is(err, service.ErrPlanDoesNotFit), errors.Is(err, service.ErrDiskRoomShort), errors.Is(err, storagebudget.ErrExceeded),
		errors.Is(err, k8s.ErrVolumeExpansionUnsupported), errors.As(err, &nodes):
		return http.StatusConflict
	case errors.Is(err, service.ErrNodePlacementUnknown):
		return http.StatusServiceUnavailable
	}
	return unsettledOr(err, http.StatusInternalServerError)
}

// isServerlessConflict is a serverless change the platform understood and will not do now: it is not
// offered here, the database cannot sleep, a sleep or wake holds its disk, or it is asleep.
func isServerlessConflict(err error) bool {
	return errors.Is(err, service.ErrServerlessUnavailable) || errors.Is(err, service.ErrServerlessOneCopy) || errors.Is(err, service.ErrServerlessNotPossible) ||
		errors.Is(err, storage.ErrWarmDiskLeased) || errors.Is(err, warmpool.ErrAsleep) || errors.Is(err, service.ErrProjectOperationRunning)
}

// isCopiesConflict is a copies request the platform understood and will not do.
func isCopiesConflict(err error) bool {
	return errors.Is(err, service.ErrCopiesAbovePlan) || errors.Is(err, service.ErrCopiesSingleHost) ||
		errors.Is(err, service.ErrCopiesUnknown) || errors.Is(err, service.ErrReadAddressNotFollowed)
}

// isReaderLoginConflict is a read-only login request the platform understood and will not do.
func isReaderLoginConflict(err error) bool {
	return errors.Is(err, service.ErrReaderLoginExists) || errors.Is(err, service.ErrReaderLoginOff) ||
		errors.Is(err, service.ErrReaderLoginRolesPending)
}

// CreateReaderLogin gives a project made before the read-only login existed
// one (EXC-955). The answer carries the password now; asking again is a 409. With
// one-time credentials off the password can also be read back from the credentials route.
func (h *ProvisioningHandler) CreateReaderLogin(w http.ResponseWriter, r *http.Request) {
	projectID := chi.URLParam(r, "projectId")
	login, err := h.svc.CreateReaderLogin(r.Context(), projectID)
	if err != nil {
		writeClusterChangeError(w, projectID, "read-only login creation", err)
		return
	}
	h.auditReaderLoginCreated(r, projectID)
	writeReaderLogin(w, login)
}

func writeReaderLogin(w http.ResponseWriter, login *service.ReaderLogin) {
	w.Header().Set(cacheControlHeader, cacheNoStore)
	writeJSONStatus(w, http.StatusCreated, map[string]string{jsonUsernameField: login.Username, "password": login.Password})
}

const (
	jsonUsernameField  = "username"
	cacheControlHeader = "Cache-Control"
	cacheNoStore       = "no-store"
)
