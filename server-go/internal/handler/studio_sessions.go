package handler

import (
	"log"
	"net/http"
	"time"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/go-chi/chi/v5"
)

// The caller's own Studio browser sessions (EXC-990): list them, end one, or end every other. Access
// keys are not sessions and are managed on their own page. Every route is session-only: a leaked CI
// token must not be able to see or end its owner's browser sessions.

const (
	auditActionSessionRevoke       = "studio_session.revoke"
	auditActionSessionRevokeOthers = "studio_session.revoke_others"
	auditResourceSession           = "studio_session"
	sessionsEnded                  = "ended"
)

type StudioSessionsHandler struct {
	store storage.StudioSessionStore
	audit auditWriter
	now   func() time.Time
}

func NewStudioSessionsHandler(store storage.StudioSessionStore, audit auditWriter) *StudioSessionsHandler {
	return &StudioSessionsHandler{store: store, audit: audit, now: time.Now}
}

// StudioSessions serves the account's own sessions from store, auditing to the sign-in audit log.
func (h *AuthHandler) StudioSessions(store storage.StudioSessionStore) *StudioSessionsHandler {
	return NewStudioSessionsHandler(store, h.auditLog)
}

func (h *StudioSessionsHandler) Routes(r chi.Router) {
	r.Get("/", h.List)
	r.Post("/revoke-others", h.RevokeOthers)
	r.Delete("/{sessionId}", h.Revoke)
}

// sessionView is one listed session. It is built field by field so the token hash can never reach the answer.
type sessionView struct {
	ID        string     `json:"id"`
	Method    string     `json:"method"`
	Network   string     `json:"network,omitempty"`
	Agent     string     `json:"agent,omitempty"`
	CreatedAt time.Time  `json:"createdAt"`
	LastUsed  *time.Time `json:"lastUsed,omitempty"`
	ExpiresAt *time.Time `json:"expiresAt,omitempty"`
	Current   bool       `json:"current"`
}

// List serves GET /api/auth/sessions/.
func (h *StudioSessionsHandler) List(w http.ResponseWriter, r *http.Request) {
	sessions, err := h.store.ListStudioSessions(r.Context(), auth.GetUser(r.Context()).ID, h.now())
	if err != nil {
		writeSessionStoreError(w, err)
		return
	}
	current := currentTokenHash(r)
	views := make([]sessionView, 0, len(sessions))
	for _, s := range sessions {
		views = append(views, sessionView{ID: s.ID, Method: s.Method, Network: s.Network, Agent: s.Agent,
			CreatedAt: s.CreatedAt, LastUsed: s.LastUsed, ExpiresAt: s.ExpiresAt, Current: s.TokenHash == current})
	}
	writeJSON(w, map[string]any{"sessions": views})
}

// Revoke serves DELETE /api/auth/sessions/{sessionId}: ends one of the caller's other sessions. The
// statement is scoped to the caller, so another account's id is a 404 like an unknown one.
func (h *StudioSessionsHandler) Revoke(w http.ResponseWriter, r *http.Request) {
	ctx, user, sessionID := r.Context(), auth.GetUser(r.Context()), chi.URLParam(r, "sessionId")
	current := currentTokenHash(r)
	ended, err := h.store.RevokeStudioSession(ctx, user.ID, sessionID, current)
	if err != nil {
		writeSessionStoreError(w, err)
		return
	}
	if !ended {
		h.refuseRevoke(w, r, user.ID, sessionID, current)
		return
	}
	h.auditEntry(r, user.ID, auditActionSessionRevoke, sessionID)
	writeJSON(w, map[string]string{statusKey: sessionsEnded})
}

// refuseRevoke tells the caller's own session (409: this browser signs out through sign-out) from an id
// that names nothing the caller holds (404).
func (h *StudioSessionsHandler) refuseRevoke(w http.ResponseWriter, r *http.Request, userID, sessionID, current string) {
	sessions, err := h.store.ListStudioSessions(r.Context(), userID, h.now())
	if err != nil {
		writeSessionStoreError(w, err)
		return
	}
	for _, s := range sessions {
		if s.ID == sessionID && s.TokenHash == current {
			httpError(w, "this is the session you are using; sign out instead", http.StatusConflict)
			return
		}
	}
	httpError(w, "session not found", http.StatusNotFound)
}

// RevokeOthers serves POST /api/auth/sessions/revoke-others: every session but the caller's own ends.
func (h *StudioSessionsHandler) RevokeOthers(w http.ResponseWriter, r *http.Request) {
	user := auth.GetUser(r.Context())
	ended, err := h.store.RevokeOtherStudioSessions(r.Context(), user.ID, currentTokenHash(r))
	if err != nil {
		writeSessionStoreError(w, err)
		return
	}
	h.auditEntry(r, user.ID, auditActionSessionRevokeOthers, user.ID)
	writeJSON(w, map[string]int64{sessionsEnded: ended})
}

func (h *StudioSessionsHandler) auditEntry(r *http.Request, actor, action, target string) {
	if h.audit == nil {
		return
	}
	now := h.now()
	err := h.audit.LogAudit(r.Context(), &domain.AuditEntry{
		UserID: actor, Action: action, Resource: auditResourceSession, ResourceID: target, IPAddress: clientIP(r), Timestamp: &now,
	})
	if err != nil {
		log.Printf("ERROR: audit %s for %s: %v", action, actor, err)
	}
}

func writeSessionStoreError(w http.ResponseWriter, err error) {
	log.Printf("ERROR: studio sessions: %v", err)
	httpError(w, msgInternalError, http.StatusInternalServerError)
}
