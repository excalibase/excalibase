package edgefn

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// EXC-1258: the runtime's answer comes from where the customer's code runs, so it is read as untrusted input.

func runtimeAnswering(t *testing.T, answer string) *RuntimeClient {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(answer))
	}))
	t.Cleanup(server.Close)
	return NewRuntimeClient(server.URL, "s")
}

func TestDeployReportingReadsTheCronJobsField(t *testing.T) {
	for name, tc := range map[string]struct {
		answer string
		known  bool
		jobs   string
	}{
		"runtime without the field": {`{"id":"a","url":"/invoke/a"}`, false, ""},
		"not JSON":                  {`ok`, false, ""},
		"a list":                    {`{"cronJobs":[]}`, true, `[]`},
		"unreadable":                {`{"cronJobs":null}`, true, `null`},
		"an oversized answer":       {`{"cronJobs":["` + strings.Repeat("x", 2<<20) + `"]}`, true, `null`},
	} {
		report, err := runtimeAnswering(t, tc.answer).DeployReporting(context.Background(), DeployRequest{ID: "a"})
		if err != nil || report.Known != tc.known || string(report.Jobs) != tc.jobs {
			t.Errorf("%s: known %v jobs %.40s err %v", name, report.Known, report.Jobs, err)
		}
	}
}

// Runtime first: a server that only asks whether the deploy landed is not disturbed by the new field.
func TestDeployIgnoresTheCronJobsField(t *testing.T) {
	if err := runtimeAnswering(t, `{"id":"a","cronJobs":null}`).Deploy(context.Background(), DeployRequest{ID: "a"}); err != nil {
		t.Fatal(err)
	}
}

func TestParseReportedCronJobsChecksThemAsInlineOnes(t *testing.T) {
	job := func(name string) string {
		return `{"name":"` + name + `","schedule":{"kind":"cron","expression":"* * * * *"},"fnRef":{"moduleName":"a","exportName":"default"},"args":{},"projectId":"other"}`
	}
	got, err := ParseReportedCronJobs(json.RawMessage("[" + job("one") + "]"))
	if err != nil || !strings.Contains(string(got), `"one"`) || strings.Contains(string(got), "other") {
		t.Errorf("%s %v", got, err)
	}
	if got, err := ParseReportedCronJobs(json.RawMessage(`[]`)); err != nil || got != nil {
		t.Errorf("an empty list: %s %v", got, err)
	}
	many := make([]string, MaxReportedCronJobs+1)
	for i := range many {
		many[i] = job(strings.Repeat("n", i+1))
	}
	for name, raw := range map[string]string{
		"null":     `null`,
		"objects":  `{}`,
		"too many": "[" + strings.Join(many, ",") + "]",
		"too big":  "[" + job(strings.Repeat("x", 300<<10)) + "]",
		"bad row":  `[{"name":"n"}]`,
		"twice":    "[" + job("one") + "," + job("one") + "]",
	} {
		if _, err := ParseReportedCronJobs(json.RawMessage(raw)); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
}

func TestImportsCronJobs(t *testing.T) {
	for code, want := range map[string]bool{
		`import { cronJobs } from "npm:@excalibase/server@0.13.0";`:                         true,
		"import {\n  query,\n  cronJobs as jobs\n} from \"npm:@excalibase/server@0.13.0\";": true,
		`import * as lib from "npm:@excalibase/server@0.13.0"; lib.cronJobs();`:             true,
		`import { query } from "npm:@excalibase/server@0.13.0"; const cronJobs = 1;`:        false,
		`import { cronJobs } from "npm:another-package";`:                                   false,
	} {
		if got := ImportsCronJobs(code); got != want {
			t.Errorf("%q: %v", code, got)
		}
	}
}

// The stores bundle again as they save: that must not erase what only the runtime could say.
func TestBundleKeepsReportedCronJobsOfALibraryBundle(t *testing.T) {
	reported := json.RawMessage(`[{"name":"n"}]`)
	for source, kept := range map[string]bool{
		`import { cronJobs } from "npm:@excalibase/server@0.13.0"; cronJobs(); export default () => 1;`: true,
		`export default () => 1;`: false,
	} {
		fn := &Function{ProjectID: "proj_p1", ID: "a", Name: "A", CronJobs: reported, Files: []File{{Path: "index.ts", Content: source}}}
		if _, err := fn.Bundle(); err != nil {
			t.Fatal(err)
		}
		if got := fn.CronJobs != nil; got != kept {
			t.Errorf("%q: kept %v", source, got)
		}
	}
}
