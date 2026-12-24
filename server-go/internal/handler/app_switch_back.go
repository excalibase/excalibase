package handler

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"time"

	"github.com/excalibase/provisioning-poc/internal/abuse"
	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/go-chi/chi/v5"
)

const (
	msgInvalidAppID           = "invalid appId"
	errSwitchBackNoSuchDeploy = "not found: no deploy of this app has that id"
)

// AppSwitcher sends an app's traffic back to the deploy kept warm in its other slot (EXC-918).
type AppSwitcher interface {
	SwitchBackApp(ctx context.Context, projectID, appID, deployID string, expectedVersion int, origin apphost.DeployOrigin, allowRestart bool) (service.SwitchBackResult, error)
}

// AppSwitchBackHandler is POST .../apps/{appId}/switch-back. The route is mounted only while blue-green is on,
// so with it off the path does not exist.
type AppSwitchBackHandler struct {
	switcher AppSwitcher
	audit    auditWriter
}

func NewAppSwitchBackHandler(switcher AppSwitcher) *AppSwitchBackHandler {
	return &AppSwitchBackHandler{switcher: switcher}
}

// SetAuditLog records each switch back that happened; nil records nothing.
func (h *AppSwitchBackHandler) SetAuditLog(audit auditWriter) { h.audit = audit }

// switchBackRequest names the deploy to go back to: the one whose copies the standby slot runs. Asking for it
// by id means a deploy that replaced it meanwhile is refused instead of switched to by surprise.
type switchBackRequest struct {
	DeployID string `json:"deployId"`
	// AllowRestart redeploys that version through the normal deploy path when its copies are no longer warm.
	AllowRestart bool `json:"allowRestart"`
}

func (h *AppSwitchBackHandler) SwitchBack(w http.ResponseWriter, r *http.Request) {
	projectID, ok := projectIDFromPath(w, r)
	if !ok {
		return
	}
	appID := chi.URLParam(r, appIDParam)
	if err := apphost.ValidateID(appID); err != nil {
		httpError(w, msgInvalidAppID, http.StatusBadRequest)
		return
	}
	version, ok := appVersionPrecondition(w, r)
	if !ok {
		return
	}
	body, err := decodeSwitchBack(w, r)
	if err != nil {
		httpError(w, err.Error(), http.StatusBadRequest)
		return
	}
	origin := apphost.DeployOrigin{Actor: actorID(r), Source: deploySource(r)}
	result, err := h.switcher.SwitchBackApp(r.Context(), projectID, appID, body.DeployID, version, origin, body.AllowRestart)
	if result.Moved {
		h.auditSwitchBack(r, appID, result)
	}
	if result.Restarted {
		h.auditRestart(r, appID, body.DeployID, result)
	}
	if err != nil {
		writeSwitchBackError(w, err)
		return
	}
	if result.Restarted {
		writeJSONStatus(w, http.StatusAccepted, restartView{deployView: newDeployView(result.Deploy), Restarted: true})
		return
	}
	writeJSON(w, newDeployView(result.Deploy))
}

// restartView is the new deploy a restart started, marked so a caller does not take it for the entry of a switch.
type restartView struct {
	deployView
	Restarted bool `json:"restarted"`
}

func decodeSwitchBack(w http.ResponseWriter, r *http.Request) (switchBackRequest, error) {
	var body switchBackRequest
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxDeployBodyBytes))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&body); err != nil && !errors.Is(err, io.EOF) {
		return body, errors.New(`the body must be JSON such as {"deployId":"<the deploy kept warm>"}`)
	}
	if err := apphost.ValidateID(body.DeployID); err != nil {
		return body, errors.New("deployId is required: the deploy the standby copies run")
	}
	return body, nil
}

func writeSwitchBackError(w http.ResponseWriter, err error) {
	if writePlanBudgetRefusal(w, err) {
		return
	}
	switch {
	case errors.Is(err, service.ErrSwitchBackOff), errors.Is(err, apphost.ErrAppNotFound):
		httpError(w, errNotFound, http.StatusNotFound)
	case errors.Is(err, apphost.ErrDeployNotFound):
		httpError(w, errSwitchBackNoSuchDeploy, http.StatusNotFound)
	case errors.Is(err, apphost.ErrAppVersionConflict):
		httpError(w, err.Error(), http.StatusPreconditionFailed)
	case errors.Is(err, service.ErrSwitchBackNoStandby), errors.Is(err, service.ErrSwitchBackExpired), errors.Is(err, service.ErrSwitchBackTooOften), errors.Is(err, service.ErrSwitchBackInvalid),
		errors.Is(err, service.ErrSwitchBackDeployRunning), errors.Is(err, service.ErrSwitchBackShapeDiffers), errors.Is(err, service.ErrSwitchBackRestartRefused),
		errors.Is(err, service.ErrProjectOperationRunning), errors.Is(err, storage.ErrProjectBusy), errors.Is(err, apphost.ErrAppBusy):
		httpError(w, err.Error(), http.StatusConflict)
	case errors.Is(err, service.ErrRollbackImageRemoved):
		httpError(w, err.Error(), http.StatusUnprocessableEntity)
	case errors.Is(err, abuse.ErrProxyApp), errors.Is(err, abuse.ErrBlockedRegistry):
		httpError(w, err.Error(), http.StatusForbidden)
	case errors.Is(err, service.ErrSwitchBackRouteNotWritten), errors.Is(err, k8s.ErrAppRollout):
		writePublicError(w, err, http.StatusBadGateway)
	case isStartRefusal(err):
		writeStartRefusal(w, err)
	case writeAppDeployRefusal(w, err):
	default:
		log.Printf("ERROR: switch back: %v", err)
		httpError(w, "the switch back failed; try again", http.StatusInternalServerError)
	}
}

// auditSwitchBack records which deploy took traffic from which, and the history entry that now stands for it.
// It runs whenever traffic moved, including a switch whose route could not be written or whose record failed
// (outcome unrecorded, with no entry): the audit is how such a move is found.
func (h *AppSwitchBackHandler) auditRestart(r *http.Request, appID, target string, result service.SwitchBackResult) {
	h.writeAudit(r, appID, map[string]string{"to": target, "entry": result.Deploy.ID, auditKeyOutcome: "restarted"})
}

func (h *AppSwitchBackHandler) auditSwitchBack(r *http.Request, appID string, result service.SwitchBackResult) {
	if h.audit == nil {
		return
	}
	details := map[string]string{"from": result.From, "to": result.To, auditKeyOutcome: "recorded"}
	if result.Deploy != nil {
		details["entry"] = result.Deploy.ID
	} else {
		details[auditKeyOutcome] = "unrecorded"
	}
	h.writeAudit(r, appID, details)
}

// writeAudit records app.switch_back with the details given.
func (h *AppSwitchBackHandler) writeAudit(r *http.Request, appID string, details map[string]string) {
	if h.audit == nil {
		return
	}
	encoded, err := json.Marshal(details)
	if err != nil {
		log.Printf("ERROR: audit app.switch_back on %s: %v", appID, err)
		return
	}
	now := time.Now()
	entry := &domain.AuditEntry{
		Action: "app.switch_back", Resource: "app", ResourceID: appID, ProjectID: chi.URLParam(r, snapshotProjectParam),
		Details: string(encoded), IPAddress: clientIP(r), Timestamp: &now, UserID: actorID(r),
	}
	if err := h.audit.LogAudit(r.Context(), entry); err != nil {
		log.Printf("ERROR: audit app.switch_back on %s: %v", appID, err)
	}
}
