package handler

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/importrun"
	"github.com/excalibase/provisioning-poc/internal/tableimport"
)

type slowTarget struct {
	fakeImportTarget
	gate chan struct{}
}

func (s *slowTarget) Load(ctx context.Context, projectID string, opts tableimport.Options, src tableimport.RecordReader, estimated int64, hooks tableimport.Hooks) (tableimport.Result, error) {
	<-s.gate
	if err := ctx.Err(); err != nil {
		return tableimport.Result{}, err
	}
	return s.fakeImportTarget.Load(ctx, projectID, opts, src, estimated, hooks)
}

func slowFixture(t *testing.T) (*importFixture, *slowTarget, chan string) {
	t.Helper()
	t.Setenv("TMPDIR", t.TempDir()) // the spool check must not see other processes' files
	f := newImportFixture(t)
	slow := &slowTarget{gate: make(chan struct{})}
	f.handler.target = slow
	announced := make(chan string, 1)
	f.handler.SetAnnouncer(func(_ context.Context, projectID string) { announced <- projectID })
	f.router.Get("/api/schema/{projectId}/import/runs", f.handler.ListRuns)
	f.router.Get("/api/schema/{projectId}/import/runs/{runId}", f.handler.GetRun)
	return f, slow, announced
}

func asyncImport(t *testing.T) *http.Request {
	t.Helper()
	req := importRequest(t, validImportOptions, "a,b\n1,2\n")
	req.Header.Set("Prefer", "respond-async")
	return req
}

func (f *importFixture) get(path string) *httptest.ResponseRecorder {
	return f.do(httptest.NewRequest(http.MethodGet, path, nil))
}

func decodeRun(t *testing.T, body []byte) importrun.Run {
	t.Helper()
	var run importrun.Run
	if err := json.Unmarshal(body, &run); err != nil {
		t.Fatalf("decode %s: %v", body, err)
	}
	return run
}

func TestImport_ALongLoadAnswers202AndIsReadBack(t *testing.T) {
	f, slow, announced := slowFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	rec := f.do(asyncImport(t).WithContext(ctx))
	cancel() // the proxy or the browser hangs up: the load goes on
	if rec.Code != http.StatusAccepted {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	run := decodeRun(t, rec.Body.Bytes())
	base := "/api/schema/" + importProject + "/import"
	if run.Status != importrun.Running || run.Table == "" || rec.Header().Get("Location") != base+"/runs/"+run.ID {
		t.Fatalf("run %+v location %q", run, rec.Header().Get("Location"))
	}
	if second := f.do(asyncImport(t)); second.Code != http.StatusTooManyRequests {
		t.Fatalf("a second import while one runs: %d", second.Code)
	}
	if got := decodeRun(t, f.get(base+"/runs/"+run.ID).Body.Bytes()); got.Status != importrun.Running {
		t.Fatalf("while loading: %+v", got)
	}
	close(slow.gate)
	if !f.handler.Runs().Wait(context.Background()) {
		t.Fatal("still running")
	}
	assertFinished(t, f, run.ID)
	select {
	case projectID := <-announced:
		if projectID != importProject {
			t.Fatalf("announced %q", projectID)
		}
	case <-time.After(time.Second):
		t.Fatal("the new schema was not announced")
	}
	if len(f.audit.entries) != 1 || f.audit.entries[0].UserID != "user-42" || f.audit.entries[0].ResourceID != importProject {
		t.Fatalf("audit %+v", f.audit.entries)
	}
	leftovers, _ := filepath.Glob(filepath.Join(os.TempDir(), spoolPattern+"*"))
	if len(leftovers) != 0 {
		t.Fatalf("spool left: %v", leftovers)
	}
	if again := f.do(asyncImport(t)); again.Code != http.StatusAccepted && again.Code != http.StatusCreated {
		t.Fatalf("the claim was not given back: %d", again.Code)
	}
}

// assertFinished reads the ended run by id and in the list.
func assertFinished(t *testing.T, f *importFixture, id string) {
	t.Helper()
	base := "/api/schema/" + importProject + "/import/runs"
	if got := decodeRun(t, f.get(base+"/"+id).Body.Bytes()); got.Status != importrun.Completed || got.Rows != 1 {
		t.Fatalf("after: %+v", got)
	}
	var list []importrun.Run
	if err := json.Unmarshal(f.get(base).Body.Bytes(), &list); err != nil || len(list) != 1 || list[0].ID != id {
		t.Fatalf("list %v %v", list, err)
	}
}

func TestImport_ARunOfAnotherProjectIsNotFound(t *testing.T) {
	f, slow, _ := slowFixture(t)
	close(slow.gate)
	run := decodeRun(t, f.do(asyncImport(t)).Body.Bytes())
	f.handler.Runs().Wait(context.Background())
	for _, path := range []string{"/api/schema/proj_other/import/runs/" + run.ID, "/api/schema/" + importProject + "/import/runs/nope"} {
		if rec := f.get(path); rec.Code != http.StatusNotFound {
			body, _ := io.ReadAll(rec.Body)
			t.Errorf("%s: %d %s", path, rec.Code, body)
		}
	}
}

type importAuditSeen struct {
	err   error
	actor any
}

type importContextAudit struct {
	*sdkKeyAudit
	seen chan importAuditSeen
}

type requestMark struct{}

func (a importContextAudit) LogAudit(ctx context.Context, entry *domain.AuditEntry) error {
	a.seen <- importAuditSeen{err: ctx.Err(), actor: ctx.Value(requestMark{})}
	return a.sdkKeyAudit.LogAudit(ctx, entry)
}

// The entry is written after the request is gone, with the request's values and none of its cancellation.
func TestImport_TheAuditEntryOfALongLoadOutlivesTheRequest(t *testing.T) {
	f, slow, _ := slowFixture(t)
	audit := importContextAudit{sdkKeyAudit: f.audit, seen: make(chan importAuditSeen, 1)}
	f.handler.audit = audit
	ctx, cancel := context.WithCancel(context.WithValue(context.Background(), requestMark{}, "kept"))
	if rec := f.do(asyncImport(t).WithContext(ctx)); rec.Code != http.StatusAccepted {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	cancel()
	close(slow.gate)
	f.handler.Runs().Wait(context.Background())
	if got := <-audit.seen; got.err != nil || got.actor != "kept" {
		t.Fatalf("audit context: %+v", got)
	}
}

// The caller reads the database's own words about their own rows; what is kept holds no cell value.
func TestImport_OnlyWhatIsKeptIsRewordedWithoutTheCell(t *testing.T) {
	const cell = "4111-secret"
	refusals := map[string]error{
		"a row": &tableimport.RowErrors{Errors: []tableimport.RowError{{Line: 2, Message: "bad " + cell,
			Stored: &tableimport.RowError{Line: 2, Message: "not a valid value"}}}},
		"a trigger's refusal": &tableimport.FileError{Msg: "the database refused: " + cell, Stored: "the database refused the import"},
	}
	for name, refusal := range refusals {
		t.Run(name, func(t *testing.T) {
			f := newImportFixture(t)
			f.target.loadErr = refusal
			rec := f.do(importRequest(t, validImportOptions, "a,b\n1,2\n"))
			if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), cell) {
				t.Fatalf("answer %d %s", rec.Code, rec.Body)
			}
			runs, err := f.handler.Runs().Recent(context.Background(), importProject, 1)
			if err != nil || len(runs) != 1 {
				t.Fatalf("runs %v %v", runs, err)
			}
			kept, _ := json.Marshal(runs[0])
			if strings.Contains(string(kept), cell) || strings.Contains(f.audit.entries[0].Details, cell) {
				t.Fatalf("kept the cell: %s / %s", kept, f.audit.entries[0].Details)
			}
		})
	}
}

func importRequest(t *testing.T, options, csv string) *http.Request {
	t.Helper()
	return multipartRequest(t, importPath(), formPart{name: "options", body: options}, formPart{name: "file", filename: "p.csv", body: csv})
}
