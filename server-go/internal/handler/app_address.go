package handler

import (
	"context"
	"log"

	"github.com/excalibase/provisioning-poc/internal/apphost"
)

// appNameReader is a runtime reader that also knows the name an app's copies carry.
type appNameReader interface {
	AppServedName(ctx context.Context, projectID, appID, appName string) (string, error)
}

// address is where the app answers. A rename moves it only with the next deploy, so until then it is the one under the
// name the app's copies carry. It is left out when the app has none, and when a renamed app's copies cannot be asked: an
// address that does not answer is worse than none.
func (h *AppHandler) address(ctx context.Context, app *apphost.App) string {
	if app.Internal {
		return ""
	}
	name := app.Name
	if reader, ok := h.restarts.(appNameReader); ok {
		ctx, cancel := context.WithTimeout(ctx, restartsReadTimeout)
		defer cancel()
		served, err := reader.AppServedName(ctx, app.ProjectID, app.ID, app.Name)
		if err != nil {
			log.Printf("app %s/%s: address: %v", app.ProjectID, app.ID, err)
			return ""
		}
		name = served
	}
	url, err := h.route.URL(name, app.ProjectID)
	if err != nil {
		return ""
	}
	return url
}
