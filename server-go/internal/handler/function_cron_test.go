package handler

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/excalibase/provisioning-poc/internal/edgefn"
)

// cronDeploy is a handler whose deploys reach a recording runtime and a mocked
// project database. A mock with no expectations refuses every statement.
type cronDeploy struct {
	h       *FunctionHandler
	runtime *orderedRuntime
	mock    sqlmock.Sqlmock
}

func newCronDeploy(t *testing.T) cronDeploy {
	t.Helper()
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	runtime := newOrderedRuntime(t)
	h, _ := newFunctionHandlerFor(t, runtime.URL)
	h.schedulerDBFn = func(context.Context, string) (*sql.DB, error) { return db, nil }
	return cronDeploy{h: h, runtime: runtime, mock: mock}
}

func (c cronDeploy) deploy(t *testing.T, jobName, module, export string) *httptest.ResponseRecorder {
	t.Helper()
	jobs, err := json.Marshal([]map[string]any{{
		"name":     jobName,
		"schedule": map[string]any{"kind": "interval", "minutes": 5},
		"fnRef":    map[string]string{"moduleName": module, "exportName": export},
		"args":     map[string]any{},
	}})
	if err != nil {
		t.Fatal(err)
	}
	source := "globalThis.__excalibase_crons = " + string(jobs) + ";\nexport default () => new Response('ok')"
	body, err := json.Marshal(map[string]any{
		"id": "hello", "name": "Hello",
		"files": []map[string]string{{"path": "index.ts", "content": source}},
	})
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	functionCreateRouter(c.h).ServeHTTP(w,
		httptest.NewRequest(http.MethodPost, "/api/projects/proj_p1/functions", strings.NewReader(string(body))))
	return w
}

func (c cronDeploy) expectOneJobSaved() {
	c.mock.ExpectBegin()
	c.mock.ExpectExec("DELETE FROM excalibase.excalibase_cron_jobs").WillReturnResult(sqlmock.NewResult(0, 0))
	c.mock.ExpectExec("INSERT INTO excalibase.excalibase_cron_jobs").WillReturnResult(sqlmock.NewResult(0, 1))
	c.mock.ExpectCommit()
}

func (c cronDeploy) assertAccepted(t *testing.T, w *httptest.ResponseRecorder) {
	t.Helper()
	if w.Code != http.StatusCreated {
		t.Fatalf("status %d: %s, want 201", w.Code, w.Body.String())
	}
	if err := c.mock.ExpectationsWereMet(); err != nil {
		t.Errorf("the job was not saved: %v", err)
	}
}

func (c cronDeploy) assertNothingDeployed(t *testing.T) {
	t.Helper()
	if n := c.runtime.count(); n != 0 {
		t.Errorf("the runtime was called %d times", n)
	}
	if fn, err := c.h.store.Get("proj_p1", "hello"); err != nil || fn != nil {
		t.Errorf("the refused function was stored: %v %v", fn, err)
	}
}

func refusalText(t *testing.T, w *httptest.ResponseRecorder, wantCode int) string {
	t.Helper()
	if w.Code != wantCode {
		t.Fatalf("status %d: %s, want %d", w.Code, w.Body.String(), wantCode)
	}
	var body map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("body %q: %v", w.Body.String(), err)
	}
	return fmt.Sprint(body["error"])
}

func TestDeployRefusesACronJobNamingAnUndeployedFunction(t *testing.T) {
	// A module name the store cannot even hold is no more deployed than a missing one.
	for _, module := range []string{"cleanup", "jobs/cleanup", "Cleanup"} {
		c := newCronDeploy(t)
		got := refusalText(t, c.deploy(t, "nightly", module, "run"), http.StatusBadRequest)
		want := fmt.Sprintf(`cron job "nightly" runs function %q, which is not deployed in this project; `+
			`deploy it first or point the job at this function`, module)
		if got != want {
			t.Errorf("answered %q, want %q", got, want)
		}
		c.assertNothingDeployed(t)
	}
}

func TestDeployAcceptsACronJobOnItsOwnFunction(t *testing.T) {
	c := newCronDeploy(t)
	c.expectOneJobSaved()
	c.assertAccepted(t, c.deploy(t, "nightly", "hello", "run"))
}

func TestDeployAcceptsACronJobOnADeployedOtherFunction(t *testing.T) {
	c := newCronDeploy(t)
	if err := c.h.store.Save(&edgefn.Function{ProjectID: "proj_p1", ID: "cleanup", Name: "Cleanup",
		Files: []edgefn.File{{Path: "index.ts", Content: "export default () => new Response('ok')"}}}); err != nil {
		t.Fatal(err)
	}
	c.expectOneJobSaved()
	c.assertAccepted(t, c.deploy(t, "nightly", "cleanup", "run"))
}

func TestDeployRefusesACronJobNameOverTheSchedulersLimit(t *testing.T) {
	c := newCronDeploy(t)
	got := refusalText(t, c.deploy(t, strings.Repeat("a", 300), "hello", "run"), http.StatusBadRequest)
	want := `cron job "` + strings.Repeat("a", 40) + `..." has a name of 300 characters; the limit is 128`
	if got != want {
		t.Errorf("answered %q, want %q", got, want)
	}
	c.assertNothingDeployed(t)
}

// The sweep counts characters, so 128 two-byte characters are within the limit.
func TestDeployAcceptsACronJobNameAtTheSchedulersLimit(t *testing.T) {
	c := newCronDeploy(t)
	c.expectOneJobSaved()
	c.assertAccepted(t, c.deploy(t, strings.Repeat("é", 128), "hello", "run"))
}

func TestDeployRefusesACronJobWithAnExportTheSweepWouldNotRun(t *testing.T) {
	c := newCronDeploy(t)
	got := refusalText(t, c.deploy(t, "nightly", "hello", "not-an-export"), http.StatusBadRequest)
	want := `cron job "nightly" runs export "not-an-export" of function "hello", which is not a valid export name`
	if got != want {
		t.Errorf("answered %q, want %q", got, want)
	}
	c.assertNothingDeployed(t)
}

type cronLookupFailingStore struct{ edgefn.Store }

func (s cronLookupFailingStore) Get(projectID, id string) (*edgefn.Function, error) {
	if id == "cleanup" {
		return nil, errors.New("platform store unavailable")
	}
	return s.Store.Get(projectID, id)
}

// A lookup that failed is not "not deployed".
func TestDeployOfACronJobDoesNotCallAFunctionUndeployedWhenTheLookupFails(t *testing.T) {
	c := newCronDeploy(t)
	c.h.store = cronLookupFailingStore{Store: c.h.store}
	got := refusalText(t, c.deploy(t, "nightly", "cleanup", "run"), http.StatusInternalServerError)
	if got != "could not check the cron jobs; try again in a moment" {
		t.Errorf("answered %q", got)
	}
	c.assertNothingDeployed(t)
}

// A refused deploy leaves the project's database alone, declared schema included.
func TestDeployWithARefusedCronJobAppliesNoSchema(t *testing.T) {
	for module, wantOpened := range map[string]bool{"gone": false, "hello": true} {
		c := newCronDeploy(t)
		opened := false
		c.h.autoMigrate = true
		c.h.SetProjectDBFn(func(context.Context, string) (*sql.DB, error) {
			opened = true
			return nil, errors.New("stop at the schema step")
		})
		source := `globalThis.__excalibase_schema = { tables: {} }; function defineSchema(s) {} defineSchema({});` +
			`globalThis.__excalibase_crons = [{"name":"n","schedule":{"kind":"interval","minutes":5},` +
			`"fnRef":{"moduleName":"` + module + `","exportName":"run"},"args":{}}];` +
			"export default () => new Response('ok')"
		body, err := json.Marshal(map[string]any{"id": "hello", "name": "Hello",
			"files": []map[string]string{{"path": "index.ts", "content": source}}})
		if err != nil {
			t.Fatal(err)
		}
		functionCreateRouter(c.h).ServeHTTP(httptest.NewRecorder(),
			httptest.NewRequest(http.MethodPost, "/api/projects/proj_p1/functions", strings.NewReader(string(body))))
		if opened != wantOpened {
			t.Errorf("job on %q: project database opened for the schema = %v, want %v", module, opened, wantOpened)
		}
	}
}

// The check is made on deploy only: a function stored before it, with a job
// pointing nowhere, is still pushed to the runtime again.
func TestPushAllFunctions_StillShipsAFunctionWithAStaleCronJob(t *testing.T) {
	runtime := newOrderedRuntime(t)
	h, _ := newFunctionHandlerFor(t, runtime.URL)
	if err := h.store.Save(&edgefn.Function{ProjectID: "proj_p1", ID: "hello", Name: "Hello", Active: true,
		Files: []edgefn.File{{Path: "index.ts", Content: "globalThis.__excalibase_crons = " +
			`[{"name":"n","schedule":{"kind":"interval","minutes":5},"fnRef":{"moduleName":"gone","exportName":"run"},"args":{}}];` +
			"\nexport default () => new Response('ok')"}}}); err != nil {
		t.Fatal(err)
	}
	if err := h.pushAllFunctions(httptest.NewRequest(http.MethodPost, "/", nil), "proj_p1"); err != nil {
		t.Fatal(err)
	}
	if runtime.count() != 1 {
		t.Errorf("the runtime was called %d times, want 1", runtime.count())
	}
}
