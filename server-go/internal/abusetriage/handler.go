package abusetriage

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"
)

const (
	defaultQueueLimit = 5
	maxQueueLimit     = 20
	maxReportBody     = 16 << 10
	// maxRunCount bounds the counters of one heartbeat; no run sees more reviews than this.
	maxRunCount = 100_000
	// clockSkew is how far ahead of the platform's clock a run's end may be.
	clockSkew = 5 * time.Minute
)

// Sentinel errors a Store returns; the handler maps each to a status.
var (
	ErrNotFound = errors.New("review not found")
	ErrNotOpen  = errors.New("review is no longer open")
	ErrDailyCap = errors.New("daily triage report cap reached")
)

// QueueItem is one open review the agent should look at: numbers only, no name and no address.
type QueueItem struct {
	ID       int64     `json:"id"`
	Signal   string    `json:"signal"`
	Peak     float64   `json:"peak"`
	LastSeen time.Time `json:"lastSeen"`
	// Retriage is true when the review was triaged before and its peak has grown a bucket since.
	Retriage bool `json:"retriage"`
}

// Saved is the outcome of storing one report.
type Saved struct {
	ID        int64
	Duplicate bool
	// Signal is the stored review's signal, for the notification.
	Signal string
}

// Store is what the triage routes read and write. SaveReport never changes a review's status.
type Store interface {
	Queue(ctx context.Context, growth float64, limit int) ([]QueueItem, error)
	Facts(ctx context.Context, reviewID int64) (Facts, error)
	SaveReport(ctx context.Context, reviewID int64, report Report, growth float64, now time.Time, dailyCap int) (Saved, error)
	RecordTriageRun(ctx context.Context, run Run) error
}

// Config is what the handler needs besides its store.
type Config struct {
	GrowthFactor float64
	DailyCap     int
	Now          func() time.Time
	// OwnerRefKey keys the HMAC behind the owner reference; the server holds it, the agent never sees it.
	OwnerRefKey []byte
	// Notifier mails a high-severity report; nil sends nothing.
	Notifier Notifier
}

// Handler serves the triage agent's three reads and two writes.
type Handler struct {
	store Store
	cfg   Config
}

// NewHandler refuses to build without an owner-reference key, so the routes cannot run with a guessable reference.
func NewHandler(store Store, cfg Config) (*Handler, error) {
	if err := CheckOwnerKey(string(cfg.OwnerRefKey)); err != nil {
		return nil, err
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	return &Handler{store: store, cfg: cfg}, nil
}

// Routes mounts the routes on r. read guards the two GETs and write the two POSTs.
func (h *Handler) Routes(r chi.Router, read, write func(http.Handler) http.Handler) {
	r.With(read).Get("/queue", h.Queue)
	r.With(read).Get("/reviews/{id}/context", h.Context)
	r.With(write).Post("/reviews/{id}/report", h.Report)
	r.With(write).Post("/runs", h.Runs)
}

// Queue lists the open reviews that have no report yet, or whose peak grew since the last one.
func (h *Handler) Queue(w http.ResponseWriter, r *http.Request) {
	limit, ok := queueLimit(r.URL.Query().Get("limit"))
	if !ok {
		writeError(w, http.StatusBadRequest, "limit must be a positive number")
		return
	}
	items, err := h.store.Queue(r.Context(), h.cfg.GrowthFactor, limit)
	if err != nil {
		serverError(w, "queue", err)
		return
	}
	if items == nil {
		items = []QueueItem{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func queueLimit(raw string) (int, bool) {
	if raw == "" {
		return defaultQueueLimit, true
	}
	limit, err := strconv.Atoi(raw)
	if err != nil || limit < 1 {
		return 0, false
	}
	return min(limit, maxQueueLimit), true
}

// Context answers the redacted view of one review.
func (h *Handler) Context(w http.ResponseWriter, r *http.Request) {
	id, ok := reviewID(w, r)
	if !ok {
		return
	}
	facts, err := h.store.Facts(r.Context(), id)
	if err != nil {
		storeError(w, "context", err)
		return
	}
	writeJSON(w, http.StatusOK, BuildContext(facts, h.cfg.Now(), h.cfg.OwnerRefKey))
}

// Report stores one report; it answers 200 for a report already stored for this review and peak.
func (h *Handler) Report(w http.ResponseWriter, r *http.Request) {
	id, ok := reviewID(w, r)
	if !ok {
		return
	}
	var report Report
	if !decodeStrict(w, r, &report) {
		return
	}
	normalized, capped, err := report.Normalize()
	if err != nil {
		writeError(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	saved, err := h.store.SaveReport(r.Context(), id, normalized, h.cfg.GrowthFactor, h.cfg.Now(), h.cfg.DailyCap)
	if err != nil {
		storeError(w, "report", err)
		return
	}
	h.notify(r.Context(), id, normalized, saved)
	status := http.StatusCreated
	if saved.Duplicate {
		status = http.StatusOK
	}
	writeJSON(w, status, map[string]any{"id": saved.ID, "capped": capped})
}

// Runs records one heartbeat of the agent's job.
func (h *Handler) Runs(w http.ResponseWriter, r *http.Request) {
	var run Run
	if !decodeStrict(w, r, &run) {
		return
	}
	if err := run.Validate(h.cfg.Now()); err != nil {
		writeError(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	if err := h.store.RecordTriageRun(r.Context(), run); err != nil {
		serverError(w, "run", err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"ok": true})
}

func reviewID(w http.ResponseWriter, r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil || id < 1 {
		writeError(w, http.StatusBadRequest, "review id must be a positive number")
		return 0, false
	}
	return id, true
}

func decodeStrict(w http.ResponseWriter, r *http.Request, into any) bool {
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxReportBody))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(into); err != nil {
		writeError(w, http.StatusBadRequest, "the body is not valid for this route")
		return false
	}
	return true
}

func storeError(w http.ResponseWriter, what string, err error) {
	switch {
	case errors.Is(err, ErrNotFound):
		writeError(w, http.StatusNotFound, "review not found")
	case errors.Is(err, ErrNotOpen):
		writeError(w, http.StatusConflict, "the review is no longer open")
	case errors.Is(err, ErrDailyCap):
		writeError(w, http.StatusTooManyRequests, "the daily report cap is reached")
	default:
		serverError(w, what, err)
	}
}

func serverError(w http.ResponseWriter, what string, err error) {
	log.Printf("abuse triage %s: %v", what, err)
	writeError(w, http.StatusInternalServerError, "internal error")
}

func writeError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, map[string]string{"error": message})
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}
