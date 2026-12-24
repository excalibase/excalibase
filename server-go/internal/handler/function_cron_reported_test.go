package handler

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"

	"github.com/excalibase/provisioning-poc/internal/edgefn"
)

// EXC-1258: jobs declared with the library's cronJobs() are not in the bundle's text, so the runtime that loaded the
// library reports them in its answer to the deploy.

const (
	libraryCronSource = `import { cronJobs } from "npm:@excalibase/server@0.13.0";
const crons = cronJobs();
crons.interval("tick", { minutes: 5 }, { moduleName: "hello", exportName: "default" }, {});
export default () => new Response("ok");`
	reportedTick = `[{"name":"tick","schedule":{"kind":"interval","minutes":5},"fnRef":{"moduleName":"hello","exportName":"default"},"args":{}}]`
	savedBefore  = `[{"name":"old","schedule":{"kind":"interval","minutes":1},"fnRef":{"moduleName":"hello","exportName":"default"},"args":{}}]`
)

func (c cronDeploy) deploySource(t *testing.T, source string) *httptest.ResponseRecorder {
	t.Helper()
	body, err := json.Marshal(map[string]any{"id": "hello", "name": "Hello",
		"files": []map[string]string{{"path": "index.ts", "content": source}}})
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	functionCreateRouter(c.h).ServeHTTP(w,
		httptest.NewRequest(http.MethodPost, "/api/projects/proj_p1/functions", strings.NewReader(string(body))))
	return w
}

func (c cronDeploy) saveVersionWithAJob(t *testing.T) {
	t.Helper()
	if err := c.h.store.Save(&edgefn.Function{ProjectID: "proj_p1", ID: "hello", Name: "Hello", CronJobs: json.RawMessage(savedBefore),
		Files: []edgefn.File{{Path: "index.ts", Content: `import { cronJobs } from "npm:@excalibase/server@0.13.0"; cronJobs(); export default () => new Response("old-version");`}}}); err != nil {
		t.Fatal(err)
	}
}

func (c cronDeploy) storedJobs(t *testing.T) string {
	t.Helper()
	fn, err := c.h.store.Get("proj_p1", "hello")
	if err != nil || fn == nil {
		t.Fatalf("read the function: %v %v", fn, err)
	}
	return string(fn.CronJobs)
}

// The transaction opened before the runtime answered knows of no job: it is dropped, not committed.
func (c cronDeploy) expectFirstSyncDropped() {
	c.mock.ExpectBegin()
	c.mock.ExpectExec("DELETE FROM excalibase.excalibase_cron_jobs").WillReturnResult(sqlmock.NewResult(0, 1))
	c.mock.ExpectRollback()
}

func TestDeploySavesTheCronJobsTheRuntimeReports(t *testing.T) {
	c := newCronDeploy(t)
	c.runtime.cronReport = reportedTick
	c.expectFirstSyncDropped()
	c.expectOneJobSaved()
	c.assertAccepted(t, c.deploySource(t, libraryCronSource))
	if got := c.storedJobs(t); !strings.Contains(got, `"tick"`) {
		t.Errorf("stored jobs %s", got)
	}
}

// A refused deploy keeps the old version and its jobs, although the runtime had loaded the new code.
func TestDeployRefusesReportedJobsThatWouldNeverRun(t *testing.T) {
	for name, tc := range map[string]struct{ report, want string }{
		"unreadable":      {"null", "could not be read"},
		"missing target":  {strings.Replace(reportedTick, `"moduleName":"hello"`, `"moduleName":"gone"`, 1), "not deployed in this project"},
		"no schedule":     {`[{"name":"tick","fnRef":{"moduleName":"hello","exportName":"default"}}]`, "schedule"},
		"same name twice": {reportedTick[:len(reportedTick)-1] + "," + reportedTick[1:], "used twice"},
	} {
		t.Run(name, func(t *testing.T) {
			c := newCronDeploy(t)
			c.saveVersionWithAJob(t)
			c.runtime.cronReport = tc.report
			c.expectFirstSyncDropped()
			got := refusalText(t, c.deploySource(t, libraryCronSource), http.StatusBadRequest)
			if !strings.Contains(got, tc.want) {
				t.Errorf("answered %q, want %q in it", got, tc.want)
			}
			if stored := c.storedJobs(t); stored != savedBefore {
				t.Errorf("stored jobs %s", stored)
			}
			if last := c.runtime.last(); !strings.Contains(last, "old-version") {
				t.Errorf("the runtime was left on %q", last)
			}
			if err := c.mock.ExpectationsWereMet(); err != nil {
				t.Errorf("the job table was touched: %v", err)
			}
		})
	}
}

// Server first: a runtime that says nothing of jobs must not cost the customer the deploy or the jobs already there.
func TestDeployOnARuntimeWithoutTheReportKeepsTheExistingJobs(t *testing.T) {
	c := newCronDeploy(t)
	c.saveVersionWithAJob(t)
	c.expectFirstSyncDropped()
	c.assertAccepted(t, c.deploySource(t, libraryCronSource))
	if got := c.storedJobs(t); got != savedBefore {
		t.Errorf("stored jobs %s", got)
	}
}

// Removing cronJobs from the code removes the jobs, on either runtime.
func TestDeployWithoutCronJobsRemovesTheOldOnes(t *testing.T) {
	for name, report := range map[string]string{"new runtime": "[]", "old runtime": ""} {
		t.Run(name, func(t *testing.T) {
			c := newCronDeploy(t)
			c.saveVersionWithAJob(t)
			c.runtime.cronReport = report
			c.mock.ExpectBegin()
			c.mock.ExpectExec("DELETE FROM excalibase.excalibase_cron_jobs").WillReturnResult(sqlmock.NewResult(0, 1))
			c.mock.ExpectCommit()
			source := `import { query } from "npm:@excalibase/server@0.13.0";
export default query({ args: {}, handler: async () => 1 });`
			c.assertAccepted(t, c.deploySource(t, source))
			if got := c.storedJobs(t); got != "" {
				t.Errorf("stored jobs %s", got)
			}
		})
	}
}

// What the caller sends is not what the code declares.
func TestDeployIgnoresCronJobsSentByTheCaller(t *testing.T) {
	c := newCronDeploy(t)
	c.expectFirstSyncDropped()
	body, err := json.Marshal(map[string]any{"id": "hello", "name": "Hello", "cronJobs": json.RawMessage(savedBefore),
		"files": []map[string]string{{"path": "index.ts", "content": libraryCronSource}}})
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	functionCreateRouter(c.h).ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/projects/proj_p1/functions", strings.NewReader(string(body))))
	c.assertAccepted(t, w)
	if got := c.storedJobs(t); got != "" {
		t.Errorf("stored jobs %s", got)
	}
}
