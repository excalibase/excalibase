package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

type copiesHistory struct{ rows []domain.DatabaseMetrics }

func (copiesHistory) AppendMetrics(context.Context, *domain.DatabaseMetrics) error { return nil }
func (h copiesHistory) GetMetricsHistory(context.Context, string, int) ([]domain.DatabaseMetrics, error) {
	return h.rows, nil
}
func (copiesHistory) PruneMetricsBefore(context.Context, time.Time) error { return nil }

func copiesRouter(t *testing.T, pods []domain.PodMetrics) http.Handler {
	t.Helper()
	store, err := storage.NewFileSystemStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	svc := service.NewMetricsService(store, k8s.NewMockClient(), t.TempDir())
	svc.SetHistory(copiesHistory{rows: []domain.DatabaseMetrics{{ProjectID: "p1", Pods: pods}}}, nil)
	r := chi.NewRouter()
	r.Route("/api/projects/{projectId}/metrics", NewMetricsHandler(svc).Routes)
	return r
}

func historyAs(t *testing.T, r http.Handler, role string) string {
	t.Helper()
	request := httptest.NewRequest(http.MethodGet, "/api/projects/p1/metrics/history", nil)
	request = request.WithContext(auth.SetUser(request.Context(), &domain.User{ID: "u1", Role: role}))
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, request)
	if rec.Code != http.StatusOK {
		t.Fatalf("history: %d %s", rec.Code, rec.Body)
	}
	return rec.Body.String()
}

var sampledCopies = []domain.PodMetrics{
	{Name: "proj-ab1-postgres-3", Role: "replica"},
	{Name: "proj-ab1-postgres-2", Role: "primary"},
	{Name: "proj-ab1-postgres-1", Role: "replica"},
}

// EXC-1070: a customer reads each copy under a name of its role, the same on every call.
func TestMetricsNameEachCopyByItsRole(t *testing.T) {
	r := copiesRouter(t, sampledCopies)
	body := historyAs(t, r, "member")
	if strings.Contains(body, "postgres") {
		t.Fatalf("a copy is named after the cluster: %s", body)
	}
	for _, want := range []string{
		`"name":"replica 2","role":"replica"`, `"name":"primary","role":"primary"`, `"name":"replica 1","role":"replica"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("want %s in %s", want, body)
		}
	}
	if again := historyAs(t, r, "member"); again != body {
		t.Errorf("the names moved: %s", again)
	}
}

func TestMetricsKeepTheRealNamesForPlatformStaff(t *testing.T) {
	body := historyAs(t, copiesRouter(t, sampledCopies), "platform_admin")
	if !strings.Contains(body, `"name":"proj-ab1-postgres-3"`) {
		t.Errorf("body: %s", body)
	}
}
