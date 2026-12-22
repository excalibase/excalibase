package handler

import (
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"strings"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/go-chi/chi/v5"
)

type MigrationHandler struct{ svc *service.MigrationService }

func NewMigrationHandler(svc *service.MigrationService) *MigrationHandler {
	return &MigrationHandler{svc: svc}
}

func (h *MigrationHandler) Routes(r chi.Router) {
	r.Get("/", h.List)
	r.Post("/", h.Apply)
	r.Post("/pending", h.Pending)
}

func (h *MigrationHandler) List(w http.ResponseWriter, r *http.Request) {
	projectID := chi.URLParam(r, "projectId")
	list, err := h.svc.ListMigrations(r.Context(), projectID)
	if err != nil {
		log.Printf("ERROR: list migrations for project %s: %v", projectID, err)
		httpError(w, "migration history could not be read", http.StatusInternalServerError)
		return
	}
	writeJSON(w, list)
}

func (h *MigrationHandler) Apply(w http.ResponseWriter, r *http.Request) {
	var req domain.MigrationRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || strings.TrimSpace(req.SQL) == "" {
		httpError(w, "a migration needs sql", http.StatusBadRequest)
		return
	}
	if user := auth.GetUser(r.Context()); user != nil {
		req.AppliedBy = user.ID
	}
	rec, err := h.svc.ApplyMigration(r.Context(), chi.URLParam(r, "projectId"), req)
	if err != nil {
		migrationFailure(w, err)
		return
	}
	writeJSON(w, rec)
}

// Pending reads the migrations in the body against the history and runs none of them.
func (h *MigrationHandler) Pending(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Migrations []domain.MigrationRequest `json:"migrations"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		httpError(w, "the body needs a migrations list", http.StatusBadRequest)
		return
	}
	plan, err := h.svc.PlanMigrations(r.Context(), chi.URLParam(r, "projectId"), body.Migrations)
	if err != nil {
		migrationFailure(w, err)
		return
	}
	writeJSON(w, map[string]any{"migrations": plan})
}

// migrationFailure answers a refusal in its own words (409, or 400 for a bad request) and anything else as the
// sanitized error.
func migrationFailure(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, service.ErrMigrationInvalid):
		httpError(w, err.Error(), http.StatusBadRequest)
	case errors.Is(err, service.ErrMigrationApplied), errors.Is(err, service.ErrMigrationDrift), errors.Is(err, service.ErrMigrationBusy):
		httpError(w, err.Error(), http.StatusConflict)
	case errors.Is(err, service.ErrMigrationNotRecorded):
		// Built by the service from the caller's own version and checksum: they need both to repair the history.
		writeCustomerWords(w, err, http.StatusInternalServerError)
	default:
		writePublicError(w, err, http.StatusInternalServerError)
	}
}
