package handler

import (
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/excalibase/provisioning-poc/internal/apphost"
)

// AppLookup finds a project's app; nil, no error, for one the project does not hold.
type AppLookup interface {
	Get(projectID, id string) (*apphost.App, error)
}

// HidePreviewApps answers 404 for a pull request preview's own app on every route under /apps/{appId}: it is the
// platform's, made and removed with its preview, so no person's request may deploy, edit, delete or give it secrets.
// A store that cannot answer fails the request rather than letting it through.
func HidePreviewApps(apps AppLookup) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			projectID, appID := chi.URLParam(r, snapshotProjectParam), chi.URLParam(r, appIDParam)
			if apphost.ValidateProjectID(projectID) != nil || apphost.ValidateID(appID) != nil {
				next.ServeHTTP(w, r) // an id no app has: the handler refuses it in its own words
				return
			}
			app, err := apps.Get(projectID, appID)
			if err != nil {
				httpError(w, "could not read the app", http.StatusInternalServerError)
				return
			}
			if app != nil && app.PreviewOf != "" {
				httpError(w, "app not found", http.StatusNotFound)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// HidePreviewApps is the guard over this handler's own store, for the routes that mount under /apps/{appId}.
func (h *AppHandler) HidePreviewApps() func(http.Handler) http.Handler {
	return HidePreviewApps(h.store)
}

// appIDParam is the route parameter that names an app under /apps/{appId}.
const appIDParam = "appId"
