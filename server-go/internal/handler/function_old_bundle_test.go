package handler

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/projectdb"
	"github.com/go-chi/chi/v5"
)

// EXC-1556: a bundle from before functions lost the NoSQL store still calls defineSchema.
const (
	declaresATable = `function defineSchema(s) { globalThis.__excalibase_schema = s; }
defineSchema({ tables: { notes: { indexes: [], searchIndexes: [], vectorIndexes: [] } } });
`
	declaresAJob = `globalThis.__excalibase_crons = [{"name":"n","schedule":{"kind":"interval","minutes":5},` +
		`"fnRef":{"moduleName":"old","exportName":"run"},"args":{}}];
`
)

// deployOn deploys one file into a project like row, whose database is opened the way production opens it.
func deployOn(t *testing.T, row domain.DatabaseInstance, source string) *httptest.ResponseRecorder {
	t.Helper()
	f := setupRestartHandler(t)
	f.runtime.start(t)
	row.ProjectID, row.OrgID, row.Namespace, row.Status = testRestartProject, "default", testRestartNS, string(domain.StatusActive)
	instances := &inMemoryInstanceStore{insts: map[string]*domain.DatabaseInstance{testRestartProject: &row}}
	opener := projectdb.NewOpener(instances, newFakeVault(), projectdb.Overrides{}, projectdb.PoolLimits{})
	t.Cleanup(opener.Close)
	f.handler.instanceStore = instances
	f.handler.SetSchedulerDBFn(opener.OpenScheduler)
	return doJSON(f.router, http.MethodPost, testRestartBase+"/", map[string]any{"id": "old", "name": "old",
		"files": []map[string]string{{"path": testIndexTS, "content": source + "export default () => new Response('ok')"}}})
}

func TestDeploy_AnOldBundleNeedsNoPostgres(t *testing.T) {
	for name, row := range map[string]domain.DatabaseInstance{
		"MySQL project":              {DBType: domain.MySQL},
		"project without a database": {NoDatabase: true},
	} {
		t.Run(name, func(t *testing.T) {
			if w := deployOn(t, row, declaresATable); w.Code != http.StatusCreated {
				t.Fatalf("an old bundle: %d %s", w.Code, w.Body.String())
			}
		})
	}
}

// A function that asks for nothing of a database deploys where there is none.
func TestDeploy_AProjectWithoutADatabaseTakesAPlainFunction(t *testing.T) {
	if w := deployOn(t, domain.DatabaseInstance{NoDatabase: true}, ""); w.Code != http.StatusCreated {
		t.Fatalf("a plain function: %d %s", w.Code, w.Body.String())
	}
}

// A schedule is kept in the project's Postgres; where there is none the deploy says so.
func TestDeploy_AScheduleWithoutPostgresIsRefusedWithItsReason(t *testing.T) {
	for name, c := range map[string]struct {
		row  domain.DatabaseInstance
		says string
	}{
		"MySQL project":              {domain.DatabaseInstance{DBType: domain.MySQL}, "not available for MySQL projects"},
		"project without a database": {domain.DatabaseInstance{NoDatabase: true}, "need a database"},
	} {
		t.Run(name, func(t *testing.T) {
			w := deployOn(t, c.row, declaresAJob)
			if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), c.says) {
				t.Fatalf("got %d %s", w.Code, w.Body.String())
			}
		})
	}
}

// 200 with "0 applied" would say the tables are there.
func TestApplySchemaFromStore_SaysThatTablesAreNotMadeHere(t *testing.T) {
	r := chi.NewRouter()
	r.Post("/api/projects/{projectId}/schema/apply", setupRestartHandler(t).handler.ApplySchemaFromStore)
	w := doJSON(r, http.MethodPost, "/api/projects/proj_a/schema/apply", nil)
	if w.Code != http.StatusGone || !strings.Contains(w.Body.String(), "no longer create tables from defineSchema") {
		t.Fatalf("got %d %s", w.Code, w.Body.String())
	}
}
