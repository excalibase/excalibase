package handler

import (
	"encoding/json"
	"net/http"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/go-chi/chi/v5"
)

const maintenanceUpdated = "updated"

const errMaintenanceWindowBody = "invalid request body: send window and durationMinutes (\"\" and 0 reset the window), " +
	"autoMinorVersionUpgrade, or all three"

// maintenanceWindowRequest tells a field the caller left out from one sent empty.
// The read-only fields of the GET answer are accepted and ignored, so that answer
// can be sent back.
type maintenanceWindowRequest struct {
	Window          *string `json:"window"`
	DurationMinutes *int    `json:"durationMinutes"`
	AutoUpgrade     *bool   `json:"autoMinorVersionUpgrade"`

	LastSkip           json.RawMessage `json:"lastSkip"`
	NextRunAt          json.RawMessage `json:"nextRunAt"`
	MinDurationMinutes json.RawMessage `json:"minDurationMinutes"`
	WindowTooShort     json.RawMessage `json:"windowTooShort"`
}

// config is false for a body that changes nothing, and for a length with no window.
func (req maintenanceWindowRequest) config() (domain.MaintenanceWindowConfig, bool) {
	cfg := domain.MaintenanceWindowConfig{AutoUpgrade: req.AutoUpgrade, KeepWindow: req.Window == nil}
	if req.DurationMinutes != nil {
		cfg.DurationMinutes = *req.DurationMinutes
	}
	if req.Window != nil {
		cfg.Window = *req.Window
		return cfg, true
	}
	return cfg, req.DurationMinutes == nil && req.AutoUpgrade != nil
}

// SetMaintenanceWindow moves or resets the weekly update window and opts the
// database in or out of the updates.
func (h *ProvisioningHandler) SetMaintenanceWindow(w http.ResponseWriter, r *http.Request) {
	projectID := chi.URLParam(r, projectParam)
	var req maintenanceWindowRequest
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&req); err != nil {
		httpError(w, errMaintenanceWindowBody, http.StatusBadRequest)
		return
	}
	cfg, ok := req.config()
	if !ok {
		httpError(w, errMaintenanceWindowBody, http.StatusBadRequest)
		return
	}
	if err := h.svc.SetMaintenanceWindow(r.Context(), projectID, cfg); err != nil {
		if writeIfPoolBusy(w, err) {
			return
		}
		httpError(w, safeError(err), unsettledOr(err, http.StatusBadRequest))
		return
	}
	writeJSON(w, map[string]string{statusKey: maintenanceUpdated})
}
