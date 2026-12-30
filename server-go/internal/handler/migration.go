package handler

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/excalibase/provisioning-poc/internal/overbreak"
	"log"
	"net/http"
	"strings"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/go-chi/chi/v5"
)

// migrationService is what the handler needs of the migration service.
type migrationService interface {
	ApplyMigration(ctx context.Context, projectID string, req domain.MigrationRequest) (*domain.MigrationRecord, error)
	ListMigrations(ctx context.Context, projectID string) ([]domain.MigrationRecord, error)
	GetMigration(ctx context.Context, projectID, id string) (*domain.MigrationRecord, error)
	PlanMigrations(ctx context.Context, projectID string, items []domain.MigrationRequest) ([]domain.MigrationPlanItem, error)
}

type MigrationHandler struct{ svc migrationService }

func NewMigrationHandler(svc *service.MigrationService) *MigrationHandler {
	return &MigrationHandler{svc: svc}
}

func newMigrationHandlerFor(svc migrationService) *MigrationHandler {
	return &MigrationHandler{svc: svc}
}

func (h *MigrationHandler) Routes(r chi.Router) {
	r.Get("/", h.List)
	r.Post("/", h.Apply)
	r.Post("/pending", h.Pending)
	r.Get("/{migrationId}", h.Get)
}

// headerLocation names the run a 202 answer points at.
const headerLocation = "Location"

// maxIdempotencyKey bounds the Idempotency-Key header a caller may send.
const maxIdempotencyKey = 100

// retryAfterSeconds is what a caller is told to wait when the replica runs as many migrations as it may.
const retryAfterSeconds = "30"

func (h *MigrationHandler) List(w http.ResponseWriter, r *http.Request) {
	projectID := chi.URLParam(r, "projectId")
	list, err := h.svc.ListMigrations(r.Context(), projectID)
	if err != nil {
		log.Printf("ERROR: list migrations for project %s: %v", projectID, err)
		httpError(w, "migration history could not be read", http.StatusInternalServerError)
		return
	}
	public := make([]domain.MigrationRecord, len(list))
	for i := range list {
		public[i] = list[i].Public()
	}
	writeJSON(w, public)
}

// Get answers one migration, RUNNING while it runs. An id the project does not hold, and one that is another
// project's, answer the same 404.
func (h *MigrationHandler) Get(w http.ResponseWriter, r *http.Request) {
	projectID := chi.URLParam(r, "projectId")
	rec, err := h.svc.GetMigration(r.Context(), projectID, chi.URLParam(r, "migrationId"))
	if errors.Is(err, service.ErrMigrationNotFound) {
		httpError(w, "migration not found", http.StatusNotFound)
		return
	}
	if err != nil {
		log.Printf("ERROR: read migration of project %s: %v", projectID, err)
		httpError(w, "the migration could not be read", http.StatusInternalServerError)
		return
	}
	writeJSON(w, rec.Public())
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
	req.Async = prefersAsync(r)
	req.IdempotencyKey = strings.TrimSpace(r.Header.Get("Idempotency-Key"))
	if len(req.IdempotencyKey) > maxIdempotencyKey {
		httpError(w, "the Idempotency-Key is at most 100 characters", http.StatusBadRequest)
		return
	}
	rec, err := h.svc.ApplyMigration(r.Context(), chi.URLParam(r, "projectId"), req)
	if err != nil {
		migrationFailure(w, err)
		return
	}
	if rec.Status == "RUNNING" {
		w.Header().Set(headerLocation, strings.TrimRight(r.URL.Path, "/")+"/"+rec.ID)
		writeJSONStatus(w, http.StatusAccepted, rec.Public())
		return
	}
	writeJSON(w, rec.Public())
}

// prefersAsync is a request that asks for its answer at once (RFC 7240: Prefer: respond-async).
func prefersAsync(r *http.Request) bool {
	for _, value := range r.Header.Values("Prefer") {
		for _, token := range strings.Split(value, ",") {
			if strings.EqualFold(strings.TrimSpace(token), "respond-async") {
				return true
			}
		}
	}
	return false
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
	if writeIfCountFailed(w, err) {
		return
	}
	switch {
	case errors.Is(err, service.ErrMigrationInvalid):
		httpError(w, err.Error(), http.StatusBadRequest)
	case errors.Is(err, service.ErrMigrationApplied), errors.Is(err, service.ErrMigrationDrift), errors.Is(err, service.ErrMigrationBusy),
		errors.Is(err, service.ErrMigrationOutcomeUnknown):
		httpError(w, err.Error(), http.StatusConflict)
	case errors.Is(err, service.ErrMigrationTooManyRuns):
		overbreak.NothingRan(w)
		w.Header().Set(headerRetryAfter, retryAfterSeconds)
		httpError(w, service.ErrMigrationTooManyRuns.Error(), http.StatusServiceUnavailable)
	case errors.Is(err, service.ErrMigrationNotRecorded):
		// Built by the service from the caller's own version and checksum: they need both to repair the history.
		writeCustomerWords(w, err, http.StatusInternalServerError)
	default:
		writePublicError(w, err, http.StatusInternalServerError)
	}
}
