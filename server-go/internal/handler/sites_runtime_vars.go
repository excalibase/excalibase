package handler

import (
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"sort"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/sites"
)

type siteEnvBody struct {
	Vars map[string]string `json:"vars"`
}

// presentDeploy marks the live deploy and leaves the site's variables out: they
// are read on their own route, which Developers alone reach.
func presentDeploy(deploy *sites.Deploy, live bool) deployResponse {
	shown := *deploy
	if shown.Server != nil {
		server := *shown.Server
		server.RuntimeVars = nil
		shown.Server = &server
	}
	return deployResponse{Deploy: &shown, Live: live}
}

func (h *SiteHandler) getEnv(w http.ResponseWriter, r *http.Request) {
	siteID, ok := sitePathID(w, r, "siteId")
	if !ok {
		return
	}
	vars, err := h.sites.RuntimeVars(r.Context(), chi.URLParam(r, "projectId"), siteID)
	if err != nil {
		writeSiteError(w, err)
		return
	}
	writeJSON(w, siteEnvBody{Vars: vars})
}

func (h *SiteHandler) putEnv(w http.ResponseWriter, r *http.Request) {
	siteID, ok := sitePathID(w, r, "siteId")
	if !ok {
		return
	}
	var body siteEnvBody
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, sites.MaxRuntimeVarsBodyBytes)).Decode(&body); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			httpError(w, "the variables are larger than a site may set", http.StatusRequestEntityTooLarge)
			return
		}
		httpError(w, errInvalidJSON, http.StatusBadRequest)
		return
	}
	if body.Vars == nil {
		httpError(w, "send vars: the whole set of variables (an empty object clears them)", http.StatusBadRequest)
		return
	}
	if err := h.sites.SetRuntimeVars(r.Context(), chi.URLParam(r, "projectId"), siteID, body.Vars); err != nil {
		writeSiteError(w, err)
		return
	}
	names := make([]string, 0, len(body.Vars))
	for name := range body.Vars {
		names = append(names, name)
	}
	sort.Strings(names)
	h.auditEnv(r, "site.env.replace", siteID, names)
	writeJSON(w, siteEnvBody{Vars: body.Vars})
}

type siteEnvValueBody struct {
	Value *string `json:"value"`
}

func (h *SiteHandler) putEnvVar(w http.ResponseWriter, r *http.Request) {
	siteID, ok := sitePathID(w, r, "siteId")
	if !ok {
		return
	}
	var body siteEnvValueBody
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, sites.MaxRuntimeVarBodyBytes)).Decode(&body); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			httpError(w, "the value is larger than a site variable may be", http.StatusRequestEntityTooLarge)
			return
		}
		httpError(w, errInvalidJSON, http.StatusBadRequest)
		return
	}
	if body.Value == nil {
		httpError(w, "send value: the variable's value", http.StatusBadRequest)
		return
	}
	name := chi.URLParam(r, "name")
	if err := h.sites.SetRuntimeVar(r.Context(), chi.URLParam(r, "projectId"), siteID, name, *body.Value); err != nil {
		writeSiteError(w, err)
		return
	}
	h.auditEnv(r, "site.env.set", siteID, []string{name})
	writeJSON(w, map[string]string{"name": name})
}

func (h *SiteHandler) deleteEnvVar(w http.ResponseWriter, r *http.Request) {
	siteID, ok := sitePathID(w, r, "siteId")
	if !ok {
		return
	}
	name := chi.URLParam(r, "name")
	if err := h.sites.DeleteRuntimeVar(r.Context(), chi.URLParam(r, "projectId"), siteID, name); err != nil {
		writeSiteError(w, err)
		return
	}
	h.auditEnv(r, "site.env.delete", siteID, []string{name})
	w.WriteHeader(http.StatusNoContent)
}

// auditEnv records a change to a site's variables by name; a value is never logged.
func (h *SiteHandler) auditEnv(r *http.Request, action, siteID string, names []string) {
	if h.audit == nil {
		return
	}
	details, _ := json.Marshal(map[string]any{"names": names})
	now := time.Now()
	entry := &domain.AuditEntry{
		Action: action, Resource: "site", ResourceID: siteID, ProjectID: chi.URLParam(r, "projectId"),
		Details: string(details), IPAddress: clientIP(r), Timestamp: &now, UserID: actorID(r),
	}
	if err := h.audit.LogAudit(r.Context(), entry); err != nil {
		log.Printf("ERROR: audit %s on site %s: %v", action, siteID, err)
	}
}

func (h *SiteHandler) listServerSecrets(w http.ResponseWriter, r *http.Request) {
	listed, err := h.sites.ServerSecretVisibility(r.Context(), chi.URLParam(r, "projectId"))
	if err != nil {
		writeSiteError(w, err)
		return
	}
	writeJSON(w, listed)
}

func (h *SiteHandler) setServerSecrets(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ServerVisible []string `json:"serverVisible"`
	}
	// A list of a hundred long secret names is bigger than a site body may be.
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxGitSettingsBytes)).Decode(&body); err != nil || body.ServerVisible == nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			httpError(w, "the list is larger than a project may mark", http.StatusRequestEntityTooLarge)
			return
		}
		httpError(w, "send serverVisible: the whole list of secret names (an empty list hides every secret)", http.StatusBadRequest)
		return
	}
	projectID := chi.URLParam(r, "projectId")
	if err := h.sites.SetServerVisibleSecrets(r.Context(), projectID, body.ServerVisible, actorID(r)); err != nil {
		writeSiteError(w, err)
		return
	}
	h.listServerSecrets(w, r)
}
