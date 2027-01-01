package handler

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// Blocked addresses (EXC-923): client addresses refused at the project's
// public port. Mounted under /db-endpoint, so reads are Developer+ and writes
// Admin+. A lift names the address in the cidr query parameter, since a CIDR's
// slash does not survive a path segment.

const (
	auditDBBanAdd    = "db_endpoint.ban.add"
	auditDBBanRemove = "db_endpoint.ban.remove"
	outcomeSaved     = "saved"

	jsonExpiresAt           = "expiresAt"
	auditResourceDBEndpoint = "db_endpoint"

	auditFailureFormat = "ERROR: audit %s on %s: %v"
)

// DBBansAPI is the slice of the endpoint service this handler uses.
type DBBansAPI interface {
	Bans(ctx context.Context, projectID string) (service.DBBansView, error)
	AddBan(ctx context.Context, projectID string, ban domain.DBEndpointBan) (service.DBBansView, error)
	RemoveBan(ctx context.Context, projectID, cidr string) (service.DBBansView, error)
}

type DBBansHandler struct {
	api   DBBansAPI
	audit auditWriter
}

func NewDBBansHandler(api DBBansAPI, audit auditWriter) *DBBansHandler {
	return &DBBansHandler{api: api, audit: audit}
}

// SetAPI wires the endpoint service, which is built after the routes.
func (h *DBBansHandler) SetAPI(api DBBansAPI) {
	h.api = api
}

func (h *DBBansHandler) Routes(r chi.Router) {
	r.Get("/", h.get)
	r.Post("/", h.post)
	r.Delete("/", h.remove)
}

// dbBansResponse: mode is enforced, stored (the allow-list wins) or host-only.
type dbBansResponse struct {
	ProjectID     string      `json:"projectId"`
	Mode          string      `json:"mode"`
	Max           int         `json:"max"`
	PublicEnabled bool        `json:"publicEnabled"`
	SingleHost    bool        `json:"singleHost,omitempty"`
	CanChange     bool        `json:"canChange"`
	Bans          []dbBanWire `json:"bans"`
}

type dbBanWire struct {
	CIDR      string    `json:"cidr"`
	Reason    string    `json:"reason"`
	Origin    string    `json:"origin"`
	Note      string    `json:"note"`
	CreatedBy string    `json:"createdBy"`
	CreatedAt time.Time `json:"createdAt"`
	ExpiresAt time.Time `json:"expiresAt"`
	Hits      int64     `json:"hits"`
}

type dbBanRequest struct {
	CIDR  string `json:"cidr"`
	Hours int    `json:"hours"`
	Note  string `json:"note"`
}

func (h *DBBansHandler) get(w http.ResponseWriter, r *http.Request) {
	projectID, ok := allowListProject(w, r)
	if !ok || !h.configured(w) {
		return
	}
	view, err := h.api.Bans(r.Context(), projectID)
	if err != nil {
		writeDBBansError(w, projectID, err)
		return
	}
	writeJSON(w, bansResponseFor(r, view))
}

func (h *DBBansHandler) post(w http.ResponseWriter, r *http.Request) {
	projectID, ok := allowListProject(w, r)
	if !ok || !h.configured(w) {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 8*1024)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	var body dbBanRequest
	if err := decoder.Decode(&body); err != nil {
		httpError(w, errInvalidRequestBody, http.StatusBadRequest)
		return
	}
	ban, err := domain.NewManualDBBan(projectID, body.CIDR, body.Hours, body.Note, actorID(r), time.Now())
	if err != nil {
		httpError(w, err.Error(), http.StatusBadRequest)
		return
	}
	view, err := h.api.AddBan(r.Context(), projectID, ban)
	h.record(r, auditDBBanAdd, projectID, map[string]any{"cidr": ban.CIDR, jsonExpiresAt: ban.ExpiresAt, "note": ban.Note}, err)
	if err != nil {
		writeDBBansError(w, projectID, err)
		return
	}
	writeJSONStatus(w, http.StatusCreated, bansResponseFor(r, view))
}

func (h *DBBansHandler) remove(w http.ResponseWriter, r *http.Request) {
	projectID, ok := allowListProject(w, r)
	if !ok || !h.configured(w) {
		return
	}
	cidr, err := domain.ParseDBBanAddress(r.URL.Query().Get("cidr"))
	if err != nil {
		httpError(w, err.Error(), http.StatusBadRequest)
		return
	}
	view, err := h.api.RemoveBan(r.Context(), projectID, cidr)
	h.record(r, auditDBBanRemove, projectID, map[string]any{"cidr": cidr}, err)
	if err != nil {
		writeDBBansError(w, projectID, err)
		return
	}
	writeJSON(w, bansResponseFor(r, view))
}

// configured fails closed while no endpoint service is wired.
func (h *DBBansHandler) configured(w http.ResponseWriter) bool {
	if h.api == nil {
		httpError(w, errDBEndpointNotConfigured, http.StatusServiceUnavailable)
		return false
	}
	return true
}

func bansResponseFor(r *http.Request, view service.DBBansView) dbBansResponse {
	bans := make([]dbBanWire, 0, len(view.Bans))
	for _, ban := range view.Bans {
		bans = append(bans, dbBanWire{CIDR: ban.CIDR, Reason: string(ban.Reason), Origin: string(ban.Origin), Note: ban.Note,
			CreatedBy: ban.CreatedBy, CreatedAt: ban.CreatedAt, ExpiresAt: ban.ExpiresAt, Hits: ban.Hits})
	}
	return dbBansResponse{
		ProjectID: view.ProjectID, Mode: string(view.Mode), Max: view.Max, PublicEnabled: view.PublicEnabled,
		SingleHost: view.SingleHost, CanChange: callerMayChangeDBEndpoint(r) && !view.SingleHost, Bans: bans,
	}
}

// record audits every attempt with its outcome, naming the actor and the
// address the request came from.
func (h *DBBansHandler) record(r *http.Request, action, projectID string, details map[string]any, failure error) {
	if h.audit == nil {
		return
	}
	details["outcome"] = outcomeSaved
	if failure != nil {
		details["outcome"] = outcomeRefused
	}
	encoded, _ := json.Marshal(details)
	now := time.Now()
	entry := &domain.AuditEntry{UserID: actorID(r), Action: action, Resource: auditResourceDBEndpoint,
		ResourceID: projectID, ProjectID: projectID, Details: string(encoded), IPAddress: clientIP(r), Timestamp: &now}
	if err := h.audit.LogAudit(r.Context(), entry); err != nil {
		log.Printf(auditFailureFormat, action, safeLog(projectID), err)
	}
}

func writeDBBansError(w http.ResponseWriter, projectID string, err error) {
	if writeIfPoolBusy(w, err) || writeIfPortRefusal(w, err) {
		return
	}
	switch {
	case errors.Is(err, service.ErrDBGuardOff), errors.Is(err, service.ErrDBBanNotFound):
		httpError(w, errNotFound, http.StatusNotFound)
	case errors.Is(err, domain.ErrInvalidDBBan):
		httpError(w, err.Error(), http.StatusBadRequest)
	case errors.Is(err, domain.ErrDBBanLimit),
		errors.Is(err, service.ErrDBBanDatapath),
		errors.Is(err, service.ErrDBEndpointUnsupported),
		errors.Is(err, storage.ErrProjectBusy):
		httpError(w, safeError(err), http.StatusConflict)
	case errors.Is(err, service.ErrDBBanNotObserved),
		errors.Is(err, service.ErrDBEndpointNotObserved),
		errors.Is(err, service.ErrDBAllowListNotObserved):
		writePublicError(w, err, http.StatusBadGateway)
	default:
		log.Printf("ERROR: blocked addresses of %s: %v", safeLog(projectID), err)
		httpError(w, "the blocked addresses could not be read or saved", http.StatusInternalServerError)
	}
}
