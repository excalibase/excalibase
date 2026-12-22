package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
	"github.com/go-chi/chi/v5"
)

func projectAlertsAt(t *testing.T, h *AlertHandler, target string) []domain.Alert {
	t.Helper()
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("projectId", "p1")
	req := httptest.NewRequest(http.MethodGet, target, nil)
	req = req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, rctx))
	w := httptest.NewRecorder()
	h.GetForProject(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("got %d", w.Code)
	}
	var out []domain.Alert
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

// EXC-1146: the open list stays the open list; ?recent=1 adds what resolved, with the database's name and no
// need for the page to show a project id.
func TestProjectAlertsRecentKeepsResolvedAndNamesTheDatabase(t *testing.T) {
	svc := service.NewAlertingService(t.TempDir())
	fired := &domain.FlexTime{Time: time.Now().Add(-time.Hour)}
	svc.AddAlert(domain.Alert{ID: "gone", ProjectID: "p1", Metric: "cpuUsagePercent", Timestamp: fired})
	svc.Track("p1", "cpuUsagePercent", false, nil)
	svc.AddAlert(domain.Alert{ID: "live", ProjectID: "p1", Metric: "memoryUsagePercent", Timestamp: fired})
	instances := fakestore.NewInstances()
	instances.Items["p1"] = &domain.DatabaseInstance{ProjectID: "p1", ProjectName: "Shop", OrgID: "o"}
	h := NewAlertHandler(svc)
	h.SetScope(instances, fakestore.NewOrgs())

	open := projectAlertsAt(t, h, "/api/alerts/project/p1/")
	if len(open) != 1 || open[0].ID != "live" || open[0].ProjectName != "Shop" {
		t.Fatalf("open list %+v, want only the open alert, named", open)
	}
	recent := projectAlertsAt(t, h, "/api/alerts/project/p1/?recent=1")
	if len(recent) != 2 || recent[1].ID != "gone" || recent[1].ResolvedAt == nil || recent[1].ProjectName != "Shop" {
		t.Fatalf("recent %+v, want both, the resolved one with its time", recent)
	}
}
