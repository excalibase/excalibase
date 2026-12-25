//go:build integration

package handler

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
)

// EXC-1258: through the deploy itself, on a real database.

const takenNameText = "The scheduled job name tick is already used by another function"

type ownerFixture struct {
	router  chi.Router
	db      *sql.DB
	runtime *orderedRuntime
}

func newOwnerFixture(t *testing.T) ownerFixture {
	t.Helper()
	db, _ := startProjectPG(t)
	runtime := newOrderedRuntime(t)
	h, _ := newFunctionHandlerFor(t, runtime.URL)
	h.schedulerDBFn = func(context.Context, string) (*sql.DB, error) { return db, nil }
	router := functionCreateRouter(h)
	router.Delete("/api/projects/{projectId}/functions/{fnId}", h.Delete)
	return ownerFixture{router: router, db: db, runtime: runtime}
}

func inlineJob(fn, job, marker string) string {
	return `globalThis.__excalibase_crons = [{"name":"` + job + `","schedule":{"kind":"interval","minutes":5},` +
		`"fnRef":{"moduleName":"` + fn + `","exportName":"default"},"args":{}}];
export default () => new Response("` + marker + `");`
}

func (f ownerFixture) deploy(t *testing.T, fn, source string) *httptest.ResponseRecorder {
	t.Helper()
	body, err := json.Marshal(map[string]any{"id": fn, "name": fn,
		"files": []map[string]string{{"path": "index.ts", "content": source}}})
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	f.router.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/projects/proj_p1/functions", strings.NewReader(string(body))))
	return w
}

func (f ownerFixture) mustDeploy(t *testing.T, fn, source string) {
	t.Helper()
	if w := f.deploy(t, fn, source); w.Code != http.StatusCreated {
		t.Fatalf("deploy %s: %d %s", fn, w.Code, w.Body.String())
	}
}

func (f ownerFixture) owner(t *testing.T, job string) string {
	t.Helper()
	var owner string
	err := f.db.QueryRow(`SELECT function_id FROM excalibase.excalibase_cron_jobs WHERE project_id = 'proj_p1' AND name = $1`, job).Scan(&owner)
	if err != nil && err != sql.ErrNoRows {
		t.Fatal(err)
	}
	return owner
}

func TestDeploy_AJobNameOfAnotherFunctionIsRefusedAndNothingChanges(t *testing.T) {
	t.Parallel()
	f := newOwnerFixture(t)
	f.mustDeploy(t, "a", inlineJob("a", "tick", "a-one"))
	f.mustDeploy(t, "b", inlineJob("b", "own", "b-one"))

	got := refusalText(t, f.deploy(t, "b", inlineJob("b", "tick", "b-two")), http.StatusBadRequest)
	if got != takenNameText {
		t.Errorf("answered %q", got)
	}
	if f.owner(t, "tick") != "a" || f.owner(t, "own") != "b" {
		t.Errorf("owners changed: tick=%q own=%q", f.owner(t, "tick"), f.owner(t, "own"))
	}
	if last := f.runtime.last(); strings.Contains(last, "b-two") {
		t.Errorf("the refused version reached the runtime")
	}
}

// The library's jobs are known only once the runtime loaded the code: it is put back.
func TestDeploy_AReportedJobNameOfAnotherFunctionPutsTheOldVersionBack(t *testing.T) {
	f := newOwnerFixture(t)
	f.mustDeploy(t, "a", inlineJob("a", "tick", "a-one"))
	f.mustDeploy(t, "b", inlineJob("b", "own", "b-one"))
	f.runtime.cronReport = `[{"name":"tick","schedule":{"kind":"interval","minutes":5},"fnRef":{"moduleName":"b","exportName":"default"},"args":{}}]`

	got := refusalText(t, f.deploy(t, "b", libraryCronSource), http.StatusBadRequest)
	if got != takenNameText {
		t.Errorf("answered %q", got)
	}
	if f.owner(t, "tick") != "a" || f.owner(t, "own") != "b" {
		t.Errorf("owners changed: tick=%q own=%q", f.owner(t, "tick"), f.owner(t, "own"))
	}
	if last := f.runtime.last(); !strings.Contains(last, "b-one") {
		t.Errorf("the runtime was left on %q", last)
	}
}

func TestDelete_FreesTheFunctionsJobNames(t *testing.T) {
	t.Parallel()
	f := newOwnerFixture(t)
	f.mustDeploy(t, "a", inlineJob("a", "tick", "a-one"))

	w := httptest.NewRecorder()
	f.router.ServeHTTP(w, httptest.NewRequest(http.MethodDelete, "/api/projects/proj_p1/functions/a", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("delete: %d %s", w.Code, w.Body.String())
	}
	if owner := f.owner(t, "tick"); owner != "" {
		t.Fatalf("the deleted function's job stayed (owner %q)", owner)
	}
	f.mustDeploy(t, "b", inlineJob("b", "tick", "b-one"))
}
