package handler

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/authz"
	"github.com/excalibase/provisioning-poc/internal/domain"
	custommw "github.com/excalibase/provisioning-poc/internal/middleware"
)

// A project's SSH tunnel switch (EXC-966). A tunnel is an internet entry to
// the database, so turning it on is an admin decision, as opening the public
// port is; reads are Developer+. Off until an admin turns it on.

const (
	auditSSHTunnelSwitchUpdate = "ssh_tunnel.switch.update"
	maxSSHTunnelSwitchBody     = 1024
	// errSSHTunnelSwitchAdminOnly answers a change from below the admin rung.
	errSSHTunnelSwitchAdminOnly = "only an admin of the project can change the SSH tunnel switch"
	// errSSHTunnelSwitchSessionOnly answers an access token or key: the switch
	// opens a network path to a database, so a leaked one must not flip it.
	errSSHTunnelSwitchSessionOnly = "this route requires a signed-in session"
	sshTunnelEnabledField         = "enabled"
	sshTunnelExceptionField       = "tunnelIgnoresAllowList"
)

// SSHTunnelSwitches is the slice of the store this handler uses.
type SSHTunnelSwitches interface {
	GetSSHTunnelSwitch(ctx context.Context, projectID string) (domain.SSHTunnelSwitchState, error)
	SetSSHTunnelSwitch(ctx context.Context, projectID string, want domain.SSHTunnelSwitch, updatedBy string) (domain.SSHTunnelSwitch, domain.SSHTunnelSwitchState, error)
}

type SSHTunnelSwitchHandler struct {
	switches SSHTunnelSwitches
	audit    auditWriter
	// access says how to connect; nil leaves it out of the answers.
	access *SSHAccessSource
}

func NewSSHTunnelSwitchHandler(switches SSHTunnelSwitches, audit auditWriter) *SSHTunnelSwitchHandler {
	return &SSHTunnelSwitchHandler{switches: switches, audit: audit}
}

func (h *SSHTunnelSwitchHandler) Routes(r chi.Router) {
	r.Get("/", h.get)
	r.Put("/", h.put)
}

// sshTunnelSwitchResponse leaves out who changed the switch: that is in the audit log.
type sshTunnelSwitchResponse struct {
	ProjectID              string  `json:"projectId"`
	Enabled                bool    `json:"enabled"`
	TunnelIgnoresAllowList bool    `json:"tunnelIgnoresAllowList"`
	UpdatedAt              *string `json:"updatedAt,omitempty"`
	CanChange              bool    `json:"canChange"`
	// Access is how to connect, when wired.
	Access *sshTunnelAccess `json:"access,omitempty"`
}

// sshTunnelSwitchRequest names both settings every time: a missing one is
// refused, never read as off or as "leave it".
type sshTunnelSwitchRequest struct {
	Enabled                *bool `json:"enabled"`
	TunnelIgnoresAllowList *bool `json:"tunnelIgnoresAllowList"`
}

func (h *SSHTunnelSwitchHandler) get(w http.ResponseWriter, r *http.Request) {
	projectID, ok := h.project(w, r)
	if !ok {
		return
	}
	state, err := h.switches.GetSSHTunnelSwitch(r.Context(), projectID)
	if err != nil {
		writeSSHTunnelSwitchError(w, projectID, err)
		return
	}
	writeJSON(w, h.response(r, state))
}

func (h *SSHTunnelSwitchHandler) put(w http.ResponseWriter, r *http.Request) {
	projectID, ok := h.project(w, r)
	if !ok {
		return
	}
	if !signedInSession(r) {
		httpError(w, errSSHTunnelSwitchSessionOnly, http.StatusForbidden)
		return
	}
	if !callerMayChangeDBEndpoint(r) {
		httpError(w, errSSHTunnelSwitchAdminOnly, http.StatusForbidden)
		return
	}
	user := auth.GetUser(r.Context())
	if user.ID == "" {
		httpError(w, errUnauthorized, http.StatusUnauthorized)
		return
	}
	want, err := decodeSSHTunnelSwitch(w, r)
	if err != nil {
		httpError(w, errInvalidRequestBody, http.StatusBadRequest)
		return
	}
	if !projectAdminMember(r) && want != (domain.SSHTunnelSwitch{}) {
		h.record(r, projectID, want, domain.SSHTunnelSwitch{}, errSSHTunnelSwitchStaffOffOnly)
		httpError(w, errSSHTunnelSwitchStaffOffOnly.Error(), http.StatusForbidden)
		return
	}
	previous, saved, err := h.switches.SetSSHTunnelSwitch(r.Context(), projectID, want, user.ID)
	h.record(r, projectID, want, previous, err)
	if err != nil {
		writeSSHTunnelSwitchError(w, projectID, err)
		return
	}
	writeJSON(w, h.response(r, saved))
}

// errSSHTunnelSwitchStaffOffOnly answers platform staff who are not an admin
// of the project: they can close the door in an incident, never open it.
var errSSHTunnelSwitchStaffOffOnly = errors.New("only an admin of the project can turn SSH tunnels on; platform staff can only turn them off")

// projectAdminMember reports whether the caller is an admin of the project by
// membership, which platform staff are not unless they also hold that role.
func projectAdminMember(r *http.Request) bool {
	access := custommw.ProjectAccessFromContext(r.Context())
	return access.MemberMay(authz.DatabaseSetSSHTunnel)
}

// signedInSession reports whether a person's Studio session made the request,
// not an access token, a key or a service principal.
func signedInSession(r *http.Request) bool {
	user := auth.GetUser(r.Context())
	return user != nil && !user.IsService() && auth.IsSessionToken(auth.GetToken(r.Context()))
}

// project is the path's project id, once the handler has a store to ask.
func (h *SSHTunnelSwitchHandler) project(w http.ResponseWriter, r *http.Request) (string, bool) {
	projectID, ok := allowListProject(w, r)
	if !ok {
		return "", false
	}
	if h.switches == nil {
		httpError(w, "SSH tunnels are not configured", http.StatusServiceUnavailable)
		return "", false
	}
	return projectID, true
}

// decodeSSHTunnelSwitch reads exactly one object with both settings present.
func decodeSSHTunnelSwitch(w http.ResponseWriter, r *http.Request) (domain.SSHTunnelSwitch, error) {
	r.Body = http.MaxBytesReader(w, r.Body, maxSSHTunnelSwitchBody)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	var body sshTunnelSwitchRequest
	if err := decoder.Decode(&body); err != nil {
		return domain.SSHTunnelSwitch{}, err
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return domain.SSHTunnelSwitch{}, domain.ErrInvalidSSHTunnelSwitch
	}
	if body.Enabled == nil || body.TunnelIgnoresAllowList == nil {
		return domain.SSHTunnelSwitch{}, domain.ErrInvalidSSHTunnelSwitch
	}
	want := domain.SSHTunnelSwitch{Enabled: *body.Enabled, IgnoresAllowList: *body.TunnelIgnoresAllowList}
	return want, want.Validate()
}

func sshTunnelSwitchResponseFor(r *http.Request, state domain.SSHTunnelSwitchState) sshTunnelSwitchResponse {
	out := sshTunnelSwitchResponse{ProjectID: state.ProjectID, Enabled: state.Enabled,
		TunnelIgnoresAllowList: state.IgnoresAllowList, CanChange: callerMayChangeDBEndpoint(r)}
	if state.UpdatedAt != nil {
		at := state.UpdatedAt.UTC().Format(time.RFC3339)
		out.UpdatedAt = &at
	}
	return out
}

func (h *SSHTunnelSwitchHandler) response(r *http.Request, state domain.SSHTunnelSwitchState) sshTunnelSwitchResponse {
	out := sshTunnelSwitchResponseFor(r, state)
	if h.access != nil {
		out.Access = h.access.describe(state.ProjectID)
	}
	return out
}

// record audits every attempt that reached the store, with its outcome.
func (h *SSHTunnelSwitchHandler) record(r *http.Request, projectID string, asked, previous domain.SSHTunnelSwitch, failure error) {
	if h.audit == nil {
		return
	}
	details := map[string]any{sshTunnelEnabledField: asked.Enabled, sshTunnelExceptionField: asked.IgnoresAllowList, auditKeyOutcome: outcomeSaved,
		"previousEnabled": previous.Enabled, "previousTunnelIgnoresAllowList": previous.IgnoresAllowList}
	if failure != nil {
		details = map[string]any{sshTunnelEnabledField: asked.Enabled, sshTunnelExceptionField: asked.IgnoresAllowList, auditKeyOutcome: outcomeRefused}
	}
	encoded, _ := json.Marshal(details)
	now := time.Now()
	entry := &domain.AuditEntry{UserID: actorID(r), Action: auditSSHTunnelSwitchUpdate, Resource: "ssh_tunnel",
		ResourceID: projectID, ProjectID: projectID, Details: string(encoded), IPAddress: clientIP(r), Timestamp: &now}
	if err := h.audit.LogAudit(r.Context(), entry); err != nil {
		log.Printf(auditFailureFormat, auditSSHTunnelSwitchUpdate, safeLog(projectID), err)
	}
}

func writeSSHTunnelSwitchError(w http.ResponseWriter, projectID string, err error) {
	if writeIfPoolBusy(w, err) {
		return
	}
	if errors.Is(err, domain.ErrInvalidSSHTunnelSwitch) {
		httpError(w, errInvalidRequestBody, http.StatusBadRequest)
		return
	}
	log.Printf("ERROR: SSH tunnel switch of %s: %v", safeLog(projectID), err)
	httpError(w, "the SSH tunnel switch could not be read or saved", http.StatusInternalServerError)
}
