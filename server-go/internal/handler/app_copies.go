package handler

import (
	"context"
	"log"
	"net/http"
	"strconv"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// copiesBeside puts the running number beside the wanted one: a change of it runs from the next deploy.
type copiesBeside struct {
	RunningReplicas           *int `json:"runningReplicas,omitempty"`
	ReplicasApplyAtNextDeploy bool `json:"replicasApplyAtNextDeploy,omitempty"`
}

// writeReadApp answers a read of one app, with what runs of it.
func (h *AppHandler) writeReadApp(r *http.Request, w http.ResponseWriter, app *apphost.App) {
	w.Header().Set("ETag", strconv.Itoa(app.Version))
	writeJSON(w, h.withCopies(r.Context(), h.withRestarts(r.Context(), h.present(r.Context(), withoutValuesUnless(callerMayReadAppValues(r), app)))))
}

// writeChangedApp answers a change of an app.
func (h *AppHandler) writeChangedApp(ctx context.Context, w http.ResponseWriter, app *apphost.App) {
	w.Header().Set("ETag", strconv.Itoa(app.Version))
	writeJSON(w, h.withCopies(ctx, h.present(ctx, app)))
}

// appCopiesReader is a runtime reader that also knows how many copies run.
type appCopiesReader interface {
	AppCopies(ctx context.Context, projectID, appID string) (k8s.AppCopies, error)
}

// withCopies adds the running number of copies; a runtime that cannot answer leaves it out.
func (h *AppHandler) withCopies(ctx context.Context, response appResponse) appResponse {
	reader, ok := h.restarts.(appCopiesReader)
	if !ok {
		return response
	}
	ctx, cancel := context.WithTimeout(ctx, restartsReadTimeout)
	defer cancel()
	copies, err := reader.AppCopies(ctx, response.ProjectID, response.ID)
	if err != nil {
		log.Printf("app %s/%s: copies: %v", response.ProjectID, response.ID, err)
	}
	response.RunningReplicas = copies.Running
	response.ReplicasApplyAtNextDeploy = copies.Deployed != nil && *copies.Deployed != response.Replicas
	return response
}
