package handler

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
	"github.com/go-chi/chi/v5"
)

// EXC-1422: a route whose service could not read the project says "try again".

func routesThatReadAProject(store storage.InstanceStore) map[string]struct {
	body  string
	route http.HandlerFunc
} {
	backups := NewBackupHandler(service.NewBackupService(store, nil, "", nil))
	audit := NewAuditHandler(service.NewAuditService(store, nil, nil))
	metrics := NewMetricsHandler(service.NewMetricsService(store, nil, ""))
	migrations := NewMigrationHandler(service.NewMigrationService(store, nil, nil))
	provisioning := NewProvisioningHandler(service.NewProvisioningService(store, nil, nil), nil)
	replicas := NewReplicaHandler(service.NewProvisioningService(store, nil, nil), nil)
	snapshots := NewSnapshotHandler(service.NewSnapshotService(store, nil))
	realtime := NewRealtimeHandler(store, nil, nil)
	type route = struct {
		body  string
		route http.HandlerFunc
	}
	return map[string]route{
		"take a backup":      {"", backups.TriggerBackup},
		"wal lag":            {"", backups.GetWalLag},
		"audit logs":         {"", audit.GetLogs},
		"audit settings":     {"", audit.GetConfig},
		"current metrics":    {"", metrics.GetCurrent},
		"apply a migration":  {`{"version":"1","sql":"SELECT 1"}`, migrations.Apply},
		"pending migrations": {`{"migrations":[{"version":"1","sql":"SELECT 1"}]}`, migrations.Pending},
		"purge backups":      {"", provisioning.PurgeBackups},
		"cancel a deletion":  {"", provisioning.CancelDeletion},
		"delete":             {"", provisioning.Delete},
		"list replicas":      {"", replicas.List},
		"snapshot":           {`{}`, snapshots.Export},
		"live tables":        {"", realtime.ListTables},
		"log drain":          {"", func(w http.ResponseWriter, _ *http.Request) { writeLogDrainError(w, "p", readFailure(store)) }},
		"document db user":   {"", func(w http.ResponseWriter, _ *http.Request) { writeMongoUserError(w, readFailure(store)) }},
	}
}

// forProject is a request whose path names the project p1.
func forProject(body string) *http.Request {
	r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
	path := chi.NewRouteContext()
	path.URLParams.Add("projectId", "p1")
	return r.WithContext(context.WithValue(r.Context(), chi.RouteCtxKey, path))
}

func TestARouteThatCannotReadTheProjectSaysTryAgain(t *testing.T) {
	store := fakestore.NewInstances()
	store.Err = errors.New("dial tcp 10.0.0.1:5432: connection refused")
	for name, c := range routesThatReadAProject(store) {
		t.Run(name, func(t *testing.T) {
			w := httptest.NewRecorder()
			c.route(w, forProject(c.body))
			if w.Code != http.StatusServiceUnavailable || w.Header().Get(headerRetryAfter) == "" {
				t.Fatalf("%d %q, want 503 with Retry-After", w.Code, w.Body)
			}
			if strings.Contains(w.Body.String(), "10.0.0.1") {
				t.Fatalf("the cause reached the caller: %s", w.Body)
			}
		})
	}
}

// readFailure is what a service returns when its read of the project fails, and
// its not found when there is none.
func readFailure(store storage.InstanceStore) error {
	if _, err := store.FindByProjectID("p"); err != nil {
		return storage.ReadFailed("the project", err)
	}
	return service.ErrProjectNotFound
}

// The other direction: a project that is not there is not "try again".
func TestARouteForAProjectThatIsNotThereDoesNotSayTryAgain(t *testing.T) {
	routes := routesThatReadAProject(fakestore.NewInstances())
	// It goes on to the vault; the project access check answers a missing project before it.
	delete(routes, "live tables")
	for name, c := range routes {
		t.Run(name, func(t *testing.T) {
			w := httptest.NewRecorder()
			c.route(w, forProject(c.body))
			if w.Code == http.StatusServiceUnavailable {
				t.Fatalf("503 %q", w.Body)
			}
		})
	}
}
