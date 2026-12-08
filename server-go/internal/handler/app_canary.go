package handler

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"time"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/go-chi/chi/v5"
)

// AppCanaries ends a canary deploy (EXC-919): a promote makes it the version that serves, an abort sends all
// traffic back to the version that served before it.
type AppCanaries interface {
	PromoteCanary(ctx context.Context, projectID, appID, deployID string, expectedVersion int) (*apphost.Deploy, error)
	AbortCanary(ctx context.Context, projectID, appID, deployID string) (*apphost.Deploy, error)
	GetDeploy(projectID, appID, deployID string) (*apphost.Deploy, error)
}

// AppCanaryHandler is POST .../deploys/{deployId}/promote and .../abort. The promote is mounted only while
// canary deploys are on; the abort always is, so a canary left running when the flag went off can be stopped.
type AppCanaryHandler struct {
	canaries AppCanaries
	audit    auditWriter
	// waitLongest bounds ?wait=true; waitPoll is how often the wait reads the deploy.
	waitLongest, waitPoll time.Duration
}

func NewAppCanaryHandler(canaries AppCanaries) *AppCanaryHandler {
	return &AppCanaryHandler{canaries: canaries}
}

// SetAuditLog records each promote and abort that happened; nil records nothing.
func (h *AppCanaryHandler) SetAuditLog(audit auditWriter) { h.audit = audit }

// SetDeployWait bounds how long a promote's ?wait=true holds a request.
func (h *AppCanaryHandler) SetDeployWait(longest time.Duration) { h.waitLongest = longest }

// Promote answers 202 once the promote is accepted: it goes on by itself, and the deploy reads succeeded when all
// traffic goes to it. With ?wait=true it answers then instead, as a waited deploy does.
//
// It needs the app's version in If-Match: a promote of a canary whose app was edited since it was looked
// at is refused instead of sending everything to a version nobody reviewed.
func (h *AppCanaryHandler) Promote(w http.ResponseWriter, r *http.Request) {
	projectID, appID, deployID, ok := canaryPath(w, r)
	if !ok {
		return
	}
	version, ok := appVersionPrecondition(w, r)
	if !ok {
		return
	}
	wait, err := deployWaitFrom(r, h.waitLongest)
	if err != nil {
		httpError(w, err.Error(), http.StatusBadRequest)
		return
	}
	deploy, err := h.canaries.PromoteCanary(r.Context(), projectID, appID, deployID, version)
	if err != nil {
		writeCanaryError(w, "promote", err)
		return
	}
	h.auditCanary(r, "app.canary_promote", appID, deployID)
	if wait == 0 {
		writeJSONStatus(w, http.StatusAccepted, newDeployView(deploy))
		return
	}
	deploy, err = awaitDeploy(r.Context(), func() (*apphost.Deploy, error) { return h.canaries.GetDeploy(projectID, appID, deployID) },
		deploy, deployWait{longest: wait, poll: h.waitPoll, done: func(d *apphost.Deploy) bool { return !d.Promoting() }})
	answerPromoted(w, deploy, err)
}

// answerPromoted writes the deploy a waited promote ended on.
func answerPromoted(w http.ResponseWriter, deploy *apphost.Deploy, err error) {
	view := newDeployView(deploy)
	switch {
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return
	case errors.Is(err, errDeployWaitEnded):
		writeJSONStatus(w, http.StatusGatewayTimeout, waitedDeployView{view, "the canary is still being promoted; it carries on: poll the deploy"})
	case err != nil:
		writeCanaryError(w, "promote", err)
	case deploy.Status == apphost.DeployStatusSucceeded:
		writeJSON(w, view)
	case deploy.Status == apphost.DeployStatusAborted:
		writeJSONStatus(w, http.StatusConflict, waitedDeployView{view, "the canary was aborted before the promote finished; the previous version kept serving"})
	default:
		writeJSONStatus(w, http.StatusUnprocessableEntity, waitedDeployView{view, "the promote did not finish: " + promoteErrorOf(deploy)})
	}
}

func promoteErrorOf(deploy *apphost.Deploy) string {
	if report := deploy.Spec.Report; report != nil && report.Strategy != nil {
		return report.Strategy.PromoteError
	}
	return ""
}

// Abort takes no version: stopping a canary is always safe to ask for again.
func (h *AppCanaryHandler) Abort(w http.ResponseWriter, r *http.Request) {
	projectID, appID, deployID, ok := canaryPath(w, r)
	if !ok {
		return
	}
	deploy, err := h.canaries.AbortCanary(r.Context(), projectID, appID, deployID)
	if err != nil {
		writeCanaryError(w, "abort", err)
		return
	}
	h.auditCanary(r, "app.canary_abort", appID, deployID)
	writeJSON(w, newDeployView(deploy))
}

func canaryPath(w http.ResponseWriter, r *http.Request) (projectID, appID, deployID string, ok bool) {
	if projectID, ok = projectIDFromPath(w, r); !ok {
		return "", "", "", false
	}
	appID = chi.URLParam(r, appIDParam)
	if apphost.ValidateID(appID) != nil {
		httpError(w, msgInvalidAppID, http.StatusBadRequest)
		return "", "", "", false
	}
	if deployID, ok = deployIDFromPath(w, r); !ok {
		return "", "", "", false
	}
	return projectID, appID, deployID, true
}

func writeCanaryError(w http.ResponseWriter, action string, err error) {
	if writePlanBudgetRefusal(w, err) {
		return
	}
	switch {
	case errors.Is(err, service.ErrCanaryOff), errors.Is(err, apphost.ErrAppNotFound), errors.Is(err, apphost.ErrDeployNotFound):
		httpError(w, errNotFound, http.StatusNotFound)
	case errors.Is(err, apphost.ErrAppVersionConflict):
		httpError(w, err.Error(), http.StatusPreconditionFailed)
	case errors.Is(err, service.ErrCanaryNotRunning), errors.Is(err, service.ErrProjectOperationRunning),
		errors.Is(err, storage.ErrProjectBusy), errors.Is(err, apphost.ErrAppBusy):
		httpError(w, err.Error(), http.StatusConflict)
	case errors.Is(err, service.ErrAppCapacity):
		httpError(w, service.ErrAppCapacity.Error(), http.StatusServiceUnavailable)
	case errors.Is(err, k8s.ErrAppRollout):
		httpError(w, err.Error(), http.StatusBadGateway)
	case isStartRefusal(err):
		writeStartRefusal(w, err)
	default:
		log.Printf("ERROR: canary %s: %v", action, err)
		httpError(w, "the canary "+action+" failed; try again", http.StatusInternalServerError)
	}
}

func (h *AppCanaryHandler) auditCanary(r *http.Request, action, appID, deployID string) {
	if h.audit == nil {
		return
	}
	details, err := json.Marshal(map[string]string{"deploy": deployID})
	if err != nil {
		log.Printf(auditFailureFormat, action, appID, err)
		return
	}
	now := time.Now()
	entry := &domain.AuditEntry{
		Action: action, Resource: "app", ResourceID: appID, ProjectID: chi.URLParam(r, snapshotProjectParam),
		Details: string(details), IPAddress: clientIP(r), Timestamp: &now, UserID: actorID(r),
	}
	if err := h.audit.LogAudit(r.Context(), entry); err != nil {
		log.Printf(auditFailureFormat, action, appID, err)
	}
}
