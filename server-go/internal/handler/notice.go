package handler

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"time"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/banner"
	"github.com/go-chi/chi/v5"
)

const (
	maxNoticeBody       = 4096
	noticeReadCacheSecs = "private, max-age=15"
	noticeCacheHeader   = "Cache-Control"
	noticeCreate        = "create"
)

// NoticeService is the banner's rules; the handler only carries them over HTTP.
type NoticeService interface {
	Create(ctx context.Context, actor banner.Actor, in banner.Input) (banner.Notice, error)
	End(ctx context.Context, actor banner.Actor, id string) error
	Recent(ctx context.Context) ([]banner.Notice, error)
	Active(ctx context.Context) (*banner.Notice, error)
}

// NoticeHandler serves the Studio notice banner (EXC-950): the admin's routes,
// mounted inside the admin console so they share its gate, and the read route
// every signed-in developer calls.
type NoticeHandler struct{ svc NoticeService }

func NewNoticeHandler(svc NoticeService) *NoticeHandler { return &NoticeHandler{svc: svc} }

// AdminRoutes mounts under /api/admin/console, behind the console's permission and session checks.
func (h *NoticeHandler) AdminRoutes(r chi.Router) {
	r.Get("/notices", h.List)
	r.Post("/notices", h.Create)
	r.Post("/notices/{noticeId}/end", h.End)
}

// ReadRoutes mounts under /api/notices; the caller has authenticated the request.
func (h *NoticeHandler) ReadRoutes(r chi.Router) {
	r.Get("/active", h.Active)
}

type noticeBody struct {
	Text     string       `json:"text"`
	Level    banner.Level `json:"level"`
	Link     string       `json:"link"`
	StartsAt time.Time    `json:"startsAt"`
	EndsAt   time.Time    `json:"endsAt"`
}

func (h *NoticeHandler) List(w http.ResponseWriter, r *http.Request) {
	list, err := h.svc.Recent(r.Context())
	if err != nil {
		noticeFailure(w, "list", err)
		return
	}
	writeJSON(w, map[string]any{"notices": list})
}

func (h *NoticeHandler) Create(w http.ResponseWriter, r *http.Request) {
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxNoticeBody))
	decoder.DisallowUnknownFields()
	var body noticeBody
	if err := decoder.Decode(&body); err != nil || decoder.Decode(&struct{}{}) != io.EOF {
		httpError(w, errInvalidRequestBody, http.StatusBadRequest)
		return
	}
	made, err := h.svc.Create(r.Context(), noticeActor(r), banner.Input{
		Text: body.Text, Level: body.Level, Link: body.Link, StartsAt: body.StartsAt, EndsAt: body.EndsAt,
	})
	if err != nil {
		noticeFailure(w, noticeCreate, err)
		return
	}
	writeJSONStatus(w, http.StatusCreated, made)
}

func (h *NoticeHandler) End(w http.ResponseWriter, r *http.Request) {
	if err := h.svc.End(r.Context(), noticeActor(r), chi.URLParam(r, "noticeId")); err != nil {
		noticeFailure(w, "end", err)
		return
	}
	writeJSON(w, map[string]bool{"ended": true})
}

// Active answers with the public fields of the open notice, or null.
func (h *NoticeHandler) Active(w http.ResponseWriter, r *http.Request) {
	active, err := h.svc.Active(r.Context())
	if err != nil {
		noticeFailure(w, "read", err)
		return
	}
	w.Header().Set(noticeCacheHeader, noticeReadCacheSecs)
	if active == nil {
		writeJSON(w, map[string]any{"notice": nil})
		return
	}
	writeJSON(w, map[string]any{"notice": active.Public()})
}

func noticeActor(r *http.Request) banner.Actor {
	actor := banner.Actor{IP: clientIP(r)}
	if user := auth.GetUser(r.Context()); user != nil {
		actor.ID = user.ID
	}
	return actor
}

func noticeFailure(w http.ResponseWriter, what string, err error) {
	switch {
	case errors.Is(err, banner.ErrInvalid):
		httpError(w, err.Error(), http.StatusBadRequest)
	case errors.Is(err, banner.ErrNotFound):
		httpError(w, err.Error(), http.StatusNotFound)
	default:
		log.Printf("ERROR: notice %s: %v", what, err)
		httpError(w, "notice request failed", http.StatusInternalServerError)
	}
}
