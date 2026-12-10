package handler

import (
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/apppreviews"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/sitebuilds"
)

// SetAuditLog records the preview opt-ins an Admin changes; nil records nothing.
func (h *AppGitHandler) SetAuditLog(audit auditWriter) { h.audit = audit }

// PreviewRoutes mounts the previews of an app (EXC-660) inside /apps/{appId}: a read for any member, the
// mode for developers and the opt-ins that reach past a preview for Admins. dark hides them with apppreviews off.
func (h *AppGitHandler) PreviewRoutes(r chi.Router, developer, admin, dark func(http.Handler) http.Handler) {
	r.With(dark).Get("/previews", h.on(h.previewSettings))
	r.With(dark, developer).Put("/previews/mode", h.on(h.setPreviewMode))
	r.With(dark, admin).Put("/previews/access", h.on(h.setPreviewAccess))
	r.With(dark, admin).Put("/previews/variables", h.on(h.setPreviewVariables))
	r.With(dark, admin).Put("/previews/database", h.on(h.setPreviewDatabase))
	r.With(dark, developer).Delete("/previews/{previewId}", h.on(h.removePreview))
}

// previewIDParam is the route parameter and the audit key for a preview's id.
const previewIDParam = "previewId"

// maxPreviewVariablesBody bounds a request: fifty variables of a few KiB each, with room for the JSON.
const maxPreviewVariablesBody = 512 << 10

func (h *AppGitHandler) setPreviewVariables(w http.ResponseWriter, r *http.Request) {
	projectID, appID, ok := projectApp(w, r)
	if !ok {
		return
	}
	var body struct {
		Variables []sitebuilds.PreviewVariableInput `json:"variables"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxPreviewVariablesBody)).Decode(&body); err != nil {
		httpError(w, errInvalidJSON, http.StatusBadRequest)
		return
	}
	settings, err := h.builds.SetAppPreviewVariables(r.Context(), projectID, appID, body.Variables)
	if err != nil {
		writeAppGitError(w, err)
		return
	}
	h.auditPreviewVariables(r, appID, body.Variables)
	writeJSON(w, settings)
}

// auditPreviewVariables records the names and where each comes from; never a value. Each variable widens what a
// preview holds.
func (h *AppGitHandler) auditPreviewVariables(r *http.Request, appID string, variables []sitebuilds.PreviewVariableInput) {
	if h.audit == nil {
		return
	}
	type named struct {
		Name string `json:"name"`
		From string `json:"from"`
		Kind string `json:"kind,omitempty"`
	}
	set := make([]named, 0, len(variables))
	for _, variable := range variables {
		set = append(set, named{Name: variable.Name, From: variable.From, Kind: string(variable.Kind)})
	}
	details, err := json.Marshal(map[string]any{"variables": set})
	if err != nil {
		log.Printf("ERROR: audit app_preview.variables.update on %s: %v", appID, err)
		return
	}
	now := time.Now()
	entry := &domain.AuditEntry{
		Action: "app_preview.variables.update", Resource: "app", ResourceID: appID, ProjectID: chi.URLParam(r, snapshotProjectParam),
		Details: string(details), IPAddress: clientIP(r), Timestamp: &now, UserID: actorID(r),
	}
	if err := h.audit.LogAudit(r.Context(), entry); err != nil {
		log.Printf("ERROR: audit app_preview.variables.update on %s: %v", appID, err)
	}
}

// setPreviewDatabase lets an app's previews read the project's database, or stops it. The body names the choice:
// a missing or non-boolean "enabled" is refused, so nothing turns on by a malformed request.
func (h *AppGitHandler) setPreviewDatabase(w http.ResponseWriter, r *http.Request) {
	projectID, appID, ok := projectApp(w, r)
	if !ok {
		return
	}
	var body struct {
		Enabled *bool `json:"enabled"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxSiteBodyBytes)).Decode(&body); err != nil || body.Enabled == nil {
		httpError(w, errInvalidJSON, http.StatusBadRequest)
		return
	}
	settings, err := h.builds.SetAppPreviewDatabase(r.Context(), projectID, appID, *body.Enabled)
	if err == nil {
		h.auditPreviewDatabase(r, appID, *body.Enabled, "")
		writeJSON(w, settings)
		return
	}
	if errors.Is(err, sitebuilds.ErrPreviewDatabaseLoginsRemain) {
		h.auditPreviewDatabase(r, appID, *body.Enabled, auditOutcomeWithdrawalFailed)
	}
	writeAppGitError(w, err)
}

// auditKeyEnabled is the audit detail that says which way the setting was changed.
const auditKeyEnabled = "enabled"

// auditOutcomeWithdrawalFailed marks a change that was saved while some previews' logins could not be taken back.
const auditOutcomeWithdrawalFailed = "withdrawal_failed"

// auditPreviewDatabase records every change of the setting: turning it on lets pull request code read the data the
// read-only login can read.
func (h *AppGitHandler) auditPreviewDatabase(r *http.Request, appID string, enabled bool, outcome string) {
	if h.audit == nil {
		return
	}
	details := map[string]any{auditKeyEnabled: enabled}
	if outcome != "" {
		details[auditKeyOutcome] = outcome
	}
	encoded, err := json.Marshal(details)
	if err != nil {
		log.Printf("ERROR: audit app_preview.database.update on %s: %v", appID, err)
		return
	}
	now := time.Now()
	entry := &domain.AuditEntry{
		Action: "app_preview.database.update", Resource: "app", ResourceID: appID, ProjectID: chi.URLParam(r, snapshotProjectParam),
		Details: string(encoded), IPAddress: clientIP(r), Timestamp: &now, UserID: actorID(r),
	}
	if err := h.audit.LogAudit(r.Context(), entry); err != nil {
		log.Printf("ERROR: audit app_preview.database.update on %s: %v", appID, err)
	}
}

func (h *AppGitHandler) previewSettings(w http.ResponseWriter, r *http.Request) {
	projectID, appID, ok := projectApp(w, r)
	if !ok {
		return
	}
	overview, err := h.builds.AppPreviewOverview(r.Context(), projectID, appID)
	if err != nil {
		writeAppGitError(w, err)
		return
	}
	if !callerMayReadAppValues(r) {
		overview.Variables = withoutPreviewValues(overview.Variables)
	}
	writeJSON(w, overview)
}

// withoutPreviewValues copies the variables with every value dropped; the stored set is never touched.
func withoutPreviewValues(variables []apphost.PreviewVariable) []apphost.PreviewVariable {
	hidden := make([]apphost.PreviewVariable, len(variables))
	for i, variable := range variables {
		variable.Value = nil
		hidden[i] = variable
	}
	return hidden
}

func (h *AppGitHandler) removePreview(w http.ResponseWriter, r *http.Request) {
	projectID, appID, ok := projectApp(w, r)
	if !ok {
		return
	}
	previewID, ok := sitePathID(w, r, previewIDParam)
	if !ok {
		return
	}
	h.auditPreviewRemoval(r, appID, previewID, removalRequested)
	err := h.builds.RemoveAppPreview(r.Context(), projectID, appID, previewID)
	h.auditPreviewRemoval(r, appID, previewID, removalOutcome(err))
	if err != nil {
		writeAppGitError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

const (
	removalRequested = "requested"
	removalRemoved   = "removed"
	removalRefused   = "refused"
	removalFailed    = "failed"
)

// removalOutcome is how a removal ended: gone, refused for a reason the person can act on, or failed.
func removalOutcome(err error) string {
	switch {
	case err == nil:
		return removalRemoved
	case errors.Is(err, apppreviews.ErrNotFound), errors.Is(err, apppreviews.ErrRemoving), errors.Is(err, sitebuilds.ErrAppPreviewsOff):
		return removalRefused
	default:
		return removalFailed
	}
}

// auditPreviewRemoval records who asked to take a preview down, once on the attempt and once with how it ended, so a removal
// the sweep finishes later still has an actor. The preview's id only, nothing it held.
func (h *AppGitHandler) auditPreviewRemoval(r *http.Request, appID, previewID, outcome string) {
	if h.audit == nil {
		return
	}
	details, err := json.Marshal(map[string]string{previewIDParam: previewID, auditKeyOutcome: outcome})
	if err != nil {
		log.Printf("ERROR: audit app_preview.remove on %s: %v", appID, err)
		return
	}
	now := time.Now()
	entry := &domain.AuditEntry{
		Action: "app_preview.remove", Resource: "app", ResourceID: appID, ProjectID: chi.URLParam(r, snapshotProjectParam),
		Details: string(details), IPAddress: clientIP(r), Timestamp: &now, UserID: actorID(r),
	}
	if err := h.audit.LogAudit(r.Context(), entry); err != nil {
		log.Printf("ERROR: audit app_preview.remove on %s: %v", appID, err)
	}
}

func (h *AppGitHandler) setPreviewMode(w http.ResponseWriter, r *http.Request) {
	projectID, appID, ok := projectApp(w, r)
	if !ok {
		return
	}
	var body struct {
		Mode string `json:"mode"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxSiteBodyBytes)).Decode(&body); err != nil {
		httpError(w, errInvalidJSON, http.StatusBadRequest)
		return
	}
	settings, err := h.builds.SetAppPreviewMode(r.Context(), projectID, appID, body.Mode)
	if err != nil {
		writeAppGitError(w, err)
		return
	}
	writeJSON(w, settings)
}

func (h *AppGitHandler) setPreviewAccess(w http.ResponseWriter, r *http.Request) {
	projectID, appID, ok := projectApp(w, r)
	if !ok {
		return
	}
	var access sitebuilds.PreviewAccess
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxSiteBodyBytes)).Decode(&access); err != nil {
		httpError(w, errInvalidJSON, http.StatusBadRequest)
		return
	}
	settings, err := h.builds.SetAppPreviewAccess(r.Context(), projectID, appID, access)
	if err != nil {
		writeAppGitError(w, err)
		return
	}
	h.auditPreviewAccess(r, appID, access)
	writeJSON(w, settings)
}

// auditPreviewAccess records the opt-ins as set: each one widens what a preview reaches.
func (h *AppGitHandler) auditPreviewAccess(r *http.Request, appID string, access sitebuilds.PreviewAccess) {
	if h.audit == nil {
		return
	}
	details, err := json.Marshal(access)
	if err != nil {
		log.Printf("ERROR: audit app_preview.access.update on %s: %v", appID, err)
		return
	}
	now := time.Now()
	entry := &domain.AuditEntry{
		Action: "app_preview.access.update", Resource: "app", ResourceID: appID, ProjectID: chi.URLParam(r, snapshotProjectParam),
		Details: string(details), IPAddress: clientIP(r), Timestamp: &now, UserID: actorID(r),
	}
	if err := h.audit.LogAudit(r.Context(), entry); err != nil {
		log.Printf("ERROR: audit app_preview.access.update on %s: %v", appID, err)
	}
}

// auditDisconnect records who disconnected an app from its repository, which also removes its previews.
func (h *AppGitHandler) auditDisconnect(r *http.Request, appID, outcome string) {
	if h.audit == nil {
		return
	}
	details, err := json.Marshal(map[string]string{auditKeyOutcome: outcome})
	if err != nil {
		log.Printf("ERROR: audit app_git.disconnect on %s: %v", appID, err)
		return
	}
	now := time.Now()
	entry := &domain.AuditEntry{
		Action: "app_git.disconnect", Resource: "app", ResourceID: appID, ProjectID: chi.URLParam(r, snapshotProjectParam),
		Details: string(details), IPAddress: clientIP(r), Timestamp: &now, UserID: actorID(r),
	}
	if err := h.audit.LogAudit(r.Context(), entry); err != nil {
		log.Printf("ERROR: audit app_git.disconnect on %s: %v", appID, err)
	}
}
