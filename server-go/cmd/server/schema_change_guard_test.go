package main

import (
	"context"
	"iter"
	"maps"
	"net/http"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/authz"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/handler"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/projectdb"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/routepolicy"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
	"github.com/go-chi/chi/v5"
)

// changesSchema are the actions that may change which tables of a project an
// app sees. Every route that writes under one of them must announce it, or the
// engine serves what it remembers for thirty minutes (EXC-437, EXC-1525, EXC-1612).
var changesSchema = map[authz.Action]bool{
	authz.SchemaRunDDL: true, authz.SchemaRunSQL: true, authz.SchemaImport: true, authz.SchemaManageRoles: true,
	authz.SchemaWriteRows: true, authz.SchemaApplyMigration: true, authz.FunctionApplySchema: true, authz.FunctionDeploy: true,
	authz.DatabaseSetRealtime: true, authz.DocumentDBSetRealtime: true, authz.DocumentDBWrite: true,
}

// keepsSchema are the other actions that write on a route of a project's
// database, each with why the route announces no schema change. A route with an
// action in neither list fails the guard: decide which it is.
var keepsSchema = map[authz.Action]string{
	authz.SchemaExplainSQL:              "runs in a read-only transaction that is rolled back",
	authz.SchemaCheckChange:             "reads the change and runs nothing",
	authz.SchemaListMigrations:          "the plan of migrations runs nothing",
	authz.SchemaRunBackfill:             "changes rows, not tables",
	authz.DocumentDBManageUsers:         "changes logins only",
	authz.DocumentDBDeclareCollections:  "its service announces the record the engine reads",
	authz.DatabaseSetPermission:         "announces a permission change itself",
	authz.DatabaseTrackFunction:         "announces a function change itself",
	authz.DatabaseSetFunctionPermission: "announces a function change itself",
	authz.DatabaseRotateCredentials:     "its service announces the new credentials",
	authz.BackupRestore:                 "its service announces the restored database when it is ready",
	authz.BackupCopy:                    "its service announces the new project when it is ready",
	authz.DatabaseRetry:                 "its service announces the project when it is ready",
	authz.BackupTrigger:                 "reads the database",
	authz.BackupSchedule:                "changes a schedule",
	authz.BackupSnapshot:                "reads the database",
	authz.DatabaseManageReplicas:        "the tables stay",
	authz.DatabaseMajorUpgrade:          "the tables stay",
	authz.DatabasePause:                 "the tables stay",
	authz.DatabaseWake:                  "the tables stay",
	authz.DatabaseResize:                "the tables stay",
	authz.DatabaseSetCopies:             "the tables stay",
	authz.DatabaseSetServerless:         "the tables stay",
	authz.DatabaseSetParameters:         "the tables stay",
	authz.DatabaseSetMaintenanceWindow:  "the tables stay",
	authz.DatabaseEnableAudit:           "the tables stay",
	authz.DatabaseUpdateEndpoint:        "who may connect, not what is there",
	authz.DatabaseSetSSHTunnel:          "who may connect, not what is there",
	authz.DatabaseCreateReadLogin:       "who may connect, not what is there",
	authz.DatabaseCreateSDKKey:          "who may connect, not what is there",
	authz.DatabaseRevokeSDKKey:          "who may connect, not what is there",
	authz.AuthManageEndUsers:            "changes end users, not tables",
	authz.MonitoringResetSlowQueries:    "statistics only",
	authz.MonitoringEnableSlowQueries:   "statistics only",
	authz.MonitoringCancelQuery:         "ends a query",
}

const collectionPattern = "/api/projects/{projectId}/documentdb/databases/{database}/collections/{collection}"

// keepsSchemaHere are single routes that change no table although others under the same action do.
var keepsSchemaHere = map[string]string{
	"POST /api/schema/{projectId}/import/preview":      "writes nothing",
	"POST " + collectionPattern + "/documents":         "documents, not collections",
	"PUT " + collectionPattern + "/documents":          "documents, not collections",
	"PATCH " + collectionPattern + "/documents":        "documents, not collections",
	"DELETE " + collectionPattern + "/documents":       "documents, not collections",
	"POST " + collectionPattern + "/indexes":           "an index shows in no API",
	"DELETE " + collectionPattern + "/indexes/{index}": "an index shows in no API",
}

// announcesWhenItEnds are routes whose work may outlive the answer, so the
// announcement is made by the work. Each names the check that it is wired.
var announcesWhenItEnds = map[string]func(*testing.T) bool{
	"POST /api/provision/{projectId}/migrations/": migrationsAnnounce,
}

// announcesAround is whether the route runs inside AnnounceSchemaChange.
func announcesAround(middlewares []func(http.Handler) http.Handler) bool {
	for _, middleware := range middlewares {
		if strings.Contains(runtime.FuncForPC(reflect.ValueOf(middleware).Pointer()).Name(), "AnnounceSchemaChange") {
			return true
		}
	}
	return false
}

// migrationsAnnounce settles a run another server left behind through the
// production wiring, and reports whether the engine was told.
func migrationsAnnounce(t *testing.T) bool {
	t.Helper()
	history := service.NewMemoryMigrationHistoryStore()
	old := &domain.UTCTime{Time: time.Now().Add(-time.Hour)}
	if _, err := history.Insert(context.Background(), domain.MigrationRecord{ID: "left", ProjectID: matrixProjectA,
		Status: "RUNNING", StartedAt: old, HeartbeatAt: old}); err != nil {
		t.Fatal(err)
	}
	instances := fakestore.NewInstances()
	migrations := service.NewMigrationService(instances, nil, service.NewMigrationHistory(history, t.TempDir()))
	schemaHandler, bus := handler.NewSchemaHandler(&projectdb.Opener{}, time.Second), &liveBus{db: &publicationDB{}}
	schemaHandler.SetPublisher(bus)
	wireSchemaHandler(service.NewProvisioningService(instances, provisioner.NewFactory(), k8s.NewMockClient()), schemaHandler, migrations)
	if settled, err := migrations.ReapOnce(context.Background()); err != nil || settled != 1 {
		t.Fatalf("settled %d, %v", settled, err)
	}
	migrations.WaitForRuns(context.Background())
	return len(bus.events) == 1 && bus.events[0].ProjectID == matrixProjectA && bus.events[0].Kind == domain.SchemaChangeKind
}

// schemaGuard collects what the walk over the routes saw.
type schemaGuard struct {
	announced int
	used      map[string]bool
}

func (g *schemaGuard) check(t *testing.T, route string, action authz.Action, middlewares []func(http.Handler) http.Handler) {
	t.Helper()
	g.used[route], g.used[string(action)] = true, true
	if keepsSchema[action] != "" || keepsSchemaHere[route] != "" {
		return
	}
	if !changesSchema[action] {
		t.Errorf("%s (%s): does it change a project's tables? Put its action into changesSchema or keepsSchema", route, action)
		return
	}
	g.announced++
	if atItsEnd := announcesWhenItEnds[route]; atItsEnd != nil {
		if !atItsEnd(t) {
			t.Errorf("%s: its work ends and the engine is not told", route)
		}
		return
	}
	if !announcesAround(middlewares) {
		t.Errorf("%s changes a project's schema and does not run inside AnnounceSchemaChange", route)
	}
}

// A route that changes a project's schema and does not say so leaves the data
// API on the old tables for half an hour. The next one is caught here.
func TestEveryRouteThatChangesTheSchemaAnnouncesIt(t *testing.T) {
	index, err := routepolicy.Index()
	if err != nil {
		t.Fatal(err)
	}
	harness, _ := policyRouter(t)
	guard := &schemaGuard{used: map[string]bool{}}
	err = chi.Walk(harness.router.(chi.Routes), func(method, pattern string, _ http.Handler, middlewares ...func(http.Handler) http.Handler) error {
		row, found := index[routepolicy.Key{Method: method, Pattern: pattern}]
		if found && isMutating(method) && (row.Database || changesSchema[row.Action]) {
			guard.check(t, method+" "+pattern, row.Action, middlewares)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if guard.announced < 30 {
		t.Errorf("only %d routes found that change a schema; the walk no longer sees them", guard.announced)
	}
	guard.checkExceptions(t)
}

// checkExceptions fails on an exception no route uses any more.
func (g *schemaGuard) checkExceptions(t *testing.T) {
	t.Helper()
	for action := range keepsSchema {
		if !g.used[string(action)] {
			t.Errorf("no route writes under %s any more; drop it from keepsSchema", action)
		}
	}
	for _, routes := range []iter.Seq[string]{maps.Keys(keepsSchemaHere), maps.Keys(announcesWhenItEnds)} {
		for route := range routes {
			if !g.used[route] {
				t.Errorf("%s is not mounted any more; drop it from the guard's exceptions", route)
			}
		}
	}
}
