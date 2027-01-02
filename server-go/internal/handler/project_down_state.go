package handler

import (
	"context"
	"encoding/json"
	"log"
	"net/http"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/orgguard"
)

// A project that is down still answers 404 to auth and the engine, which stop
// serving it. These headers tell them it is there, so their answer to its
// users is "unavailable" and not "not found" (EXC-1252, EXC-1296).
const (
	projectStateHeader      = "X-Excalibase-Project-State"
	projectStateRestoring   = "restoring"
	projectStateUnavailable = "unavailable"
	// The /info 404 also names the project's key and org: auth resolves a db- id
	// and checks the org in the URL with them.
	projectKeyHeader = "X-Excalibase-Project-Key"
	projectOrgHeader = "X-Excalibase-Project-Org"
)

// downState is what a project that is not servable may be said to be; "" for
// one that reads as gone.
func downState(inst *domain.DatabaseInstance) string {
	switch {
	case inst.Status == string(domain.StatusPendingDeletion):
		// Until the deletion is due its owner can cancel it (EXC-1653).
		return projectStateUnavailable
	case inst.Status != string(domain.StatusRestoring):
		return ""
	case inst.CurrentStep == domain.RestoreStepRestoreStopped:
		// A restore that failed stays so until someone acts.
		return projectStateUnavailable
	}
	return projectStateRestoring
}

// sayDownState sets the state header for a service caller, and reports whether
// it did. A suspended owner's project reads as gone whatever its state.
func sayDownState(ctx context.Context, w http.ResponseWriter, guard *orgguard.Guard, inst *domain.DatabaseInstance) bool {
	state := downState(inst)
	if state == "" || !auth.IsPlatformServicePrincipal(auth.GetUser(ctx), auth.GetToken(ctx)) || guard.CheckServingFresh(ctx, inst.ProjectID) != nil {
		return false
	}
	w.Header().Set(projectStateHeader, state)
	return true
}

// answerInfoDownState writes the marked 404 of /info, with what auth and the
// engine need to answer for the project: its key, its org and its allowlist. It
// writes nothing, and reports false, where no mark may be given.
func (h *ProvisioningHandler) answerInfoDownState(w http.ResponseWriter, r *http.Request, inst *domain.DatabaseInstance) bool {
	if h.orgStore == nil || !sayDownState(r.Context(), w, h.servingGuard, inst) {
		return false
	}
	// The key always: without it a db- id would be kept as unknown.
	w.Header().Set(projectKeyHeader, inst.ProjectID)
	// An org that cannot be read is left out; auth then tells nothing of the org's projects.
	if org, err := h.orgStore.FindOrgByID(r.Context(), inst.OrgID); err == nil && org != nil {
		w.Header().Set(projectOrgHeader, org.Slug)
	}
	body := map[string]any{outcomeError: errProjectNotFound, statusKey: http.StatusNotFound}
	// Without the list a browser app cannot read the answer; an unreadable one grants nothing.
	if origins, err := h.corsOriginsForInfo(r.Context(), inst.ProjectID); err != nil {
		log.Printf("ERROR: allowlist of down project %s: %v", inst.ProjectID, err)
	} else {
		body["corsAllowedOrigins"] = origins
	}
	w.Header().Set(hdrContentType, mimeJSON)
	w.WriteHeader(http.StatusNotFound)
	if err := json.NewEncoder(w).Encode(body); err != nil {
		log.Printf("WARN: write /info of down project %s: %v", inst.ProjectID, err)
	}
	return true
}
