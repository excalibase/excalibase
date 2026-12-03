package main

import (
	"net/http"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/handler"
)

// previewAwareApps answers an ordinary app for most ids and a pull request preview's own app for one.
type previewAwareApps struct{ apphost.Store }

const previewAppID = "app-preview-1"

func (previewAwareApps) Get(projectID, id string) (*apphost.App, error) {
	app := &apphost.App{ID: id, ProjectID: projectID, Name: id, Image: "nginx:1"}
	if id == previewAppID {
		app.PreviewOf = "app-parent"
	}
	return app, nil
}

// EXC-660: the production router answers 404 for a preview's own app on every route under /apps/{appId}.
func TestAppRoutes_AnswerNotFoundForAPreviewsOwnApp(t *testing.T) {
	cfg := config.AppConfig{DeploymentMode: "selfhosted", AppHostingEnabled: true}
	router, who, _ := buildMatrixWith(t, cfg, func(deps *handlerDeps) {
		deps.appHandler = handler.NewAppHandler(previewAwareApps{}, nil, apphost.Route{})
	})
	base := "/api/projects/" + matrixProjectA + "/apps/"
	for _, route := range []struct{ method, suffix string }{
		{http.MethodGet, ""}, {http.MethodPatch, ""}, {http.MethodDelete, ""}, {http.MethodPost, "/deploy"},
		{http.MethodPost, "/pause"}, {http.MethodPost, "/resume"}, {http.MethodPost, "/disk"}, {http.MethodGet, "/deploys"},
		{http.MethodGet, "/logs"}, {http.MethodPut, "/secrets/API_KEY"},
	} {
		got := matrixRequest(router, route.method, base+previewAppID+route.suffix, who[callerDeveloper])
		if got != http.StatusNotFound {
			t.Errorf("%s %s on a preview's app = %d, want 404", route.method, route.suffix, got)
		}
	}
	// The guard is not a blanket 404: an ordinary app is read as before.
	if got := matrixRequest(router, http.MethodGet, base+"app-ordinary", who[callerDeveloper]); got != http.StatusOK {
		t.Errorf("an ordinary app answered %d, want 200", got)
	}
}
