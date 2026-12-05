package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/handler"
	custommw "github.com/excalibase/provisioning-poc/internal/middleware"
)

func postAPIImpact(t *testing.T, query string, configure func(*handlerDeps)) *httptest.ResponseRecorder {
	t.Helper()
	router, who, _ := buildMatrixWith(t, config.AppConfig{DeploymentMode: "selfhosted"}, configure)
	req := httptest.NewRequest(http.MethodPost, "/api/schema/"+matrixProjectA+"/api-impact"+query,
		strings.NewReader(`{"changes":[{"op":"drop_table","table":"orders"}]}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+who[callerDeveloper])
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	return w
}

// EXC-936: the route a test mounts by hand must be the one production mounts.
// An invalid ?schema= is refused by the route's own guard, which a route that
// is not mounted never reaches.
func TestAPIImpactIsMountedAndRefusesAnInvalidSchemaParam(t *testing.T) {
	w := postAPIImpact(t, "?schema=bad%20name", func(deps *handlerDeps) {
		deps.schemaHandler = handler.NewSchemaHandler(closedPools{}, time.Second)
	})
	if w.Code != http.StatusBadRequest {
		t.Fatalf("got %d %s", w.Code, w.Body.String())
	}
}

// Reading the impact of a change runs nothing, so it is no schema change and no project activity.
func TestAPIImpactAnnouncesNoSchemaChange(t *testing.T) {
	published, activity := &publishedChanges{}, &recordedActivity{}
	w := postAPIImpact(t, "", func(deps *handlerDeps) {
		schemaHandler := handler.NewSchemaHandler(closedPools{}, time.Second)
		schemaHandler.SetPublisher(published)
		deps.schemaHandler = schemaHandler
		deps.activity = custommw.ProjectActivity(activity)
	})
	if w.Code == http.StatusNotFound || w.Code == http.StatusMethodNotAllowed {
		t.Fatalf("the route is not mounted: %d", w.Code)
	}
	if len(published.events) != 0 || len(activity.projects) != 0 {
		t.Errorf("an impact read announced a change %+v or counted as activity %v", published.events, activity.projects)
	}
}
