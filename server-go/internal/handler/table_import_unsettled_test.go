package handler

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/importrun"
	"github.com/excalibase/provisioning-poc/internal/tableimport"
)

// lostTarget loads, then loses the connection before the commit is answered.
type lostTarget struct {
	fakeImportTarget
	lost bool
}

func (l *lostTarget) Load(ctx context.Context, projectID string, opts tableimport.Options, src tableimport.RecordReader, estimated int64, hooks tableimport.Hooks) (tableimport.Result, error) {
	if !l.lost {
		return l.fakeImportTarget.Load(ctx, projectID, opts, src, estimated, hooks)
	}
	if err := hooks.Begun(ctx, "42"); err != nil {
		return tableimport.Result{}, err
	}
	return tableimport.Result{}, errors.New("connection reset")
}

type statusProbe struct {
	status string
	err    error
}

func (p *statusProbe) Exists(string) (bool, error) { return true, nil }
func (p *statusProbe) TxStatus(context.Context, string, string) (string, error) {
	return p.status, p.err
}
func (p *statusProbe) EndSessions(context.Context, string, string) error { return nil }

type unsettled struct {
	*importFixture
	target    *lostTarget
	probe     *statusProbe
	store     *importrun.MemoryStore
	announced chan string
	run       importrun.Run
}

// lostImport imports into public.people over a connection that drops while the database cannot be asked.
func lostImport(t *testing.T) *unsettled {
	t.Helper()
	u := &unsettled{importFixture: newImportFixture(t), target: &lostTarget{lost: true},
		probe: &statusProbe{err: errors.New("the database is starting up")}, store: importrun.NewMemoryStore(),
		announced: make(chan string, 2*recentRuns)}
	u.handler.target = u.target
	u.handler.SetRuns(u.store, u.probe)
	u.handler.SetAnnouncer(func(_ context.Context, projectID string) { u.announced <- projectID })
	rec := u.do(importRequest(t, validImportOptions, "name,age\nann,31\n"))
	if rec.Code != http.StatusAccepted || rec.Header().Get("Location") == "" {
		t.Fatalf("a lost connection: %d %s", rec.Code, rec.Body)
	}
	u.run = decodeRun(t, rec.Body.Bytes())
	if u.run.Status != importrun.Running || !u.run.Accepted || !u.run.Checking {
		t.Fatalf("answered %+v", u.run)
	}
	if kept := u.kept(t); !kept.Accepted || !kept.Checking || kept.Status != importrun.Running {
		t.Fatalf("kept %+v", kept)
	}
	u.target.lost = false
	return u
}

func (u *unsettled) kept(t *testing.T) importrun.Run {
	t.Helper()
	run, err := u.store.Get(context.Background(), importProject, u.run.ID)
	if err != nil || run == nil {
		t.Fatalf("run %v %v", run, err)
	}
	return *run
}

func (u *unsettled) importInto(t *testing.T, table string) *httptest.ResponseRecorder {
	t.Helper()
	return u.do(importRequest(t, strings.Replace(validImportOptions, `"table":"people"`, `"table":"`+table+`"`, 1), "name,age\nann,31\n"))
}

// reap lets the run be silent for age, then settles what can be.
func (u *unsettled) reap(t *testing.T, age time.Duration) {
	t.Helper()
	if _, err := u.store.Heartbeat(context.Background(), importProject, u.run.ID, time.Now().Add(-age)); err != nil {
		t.Fatal(err)
	}
	if _, err := u.handler.Runs().ReapOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func (u *unsettled) lastAudit(t *testing.T) map[string]any {
	t.Helper()
	entry := u.audit.entries[len(u.audit.entries)-1]
	var details map[string]any
	if err := json.Unmarshal([]byte(entry.Details), &details); err != nil {
		t.Fatal(err)
	}
	if entry.UserID != "user-42" || entry.ResourceID != importProject || details["table"] != "people" {
		t.Fatalf("audit %+v", entry)
	}
	return details
}

func TestImport_ATableWithAnUnsettledImportRefusesAnother(t *testing.T) {
	u := lostImport(t)
	rec := u.importInto(t, "people")
	want := "An earlier import into public.people is not confirmed yet: its rows may already be saved. Wait for its result, or check the table, before importing into it again."
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), want) || u.target.calls != 0 {
		t.Fatalf("the same table: %d %s, loads %d", rec.Code, rec.Body, u.target.calls)
	}
	// Newer imports do not hide it.
	for i := range recentRuns + 1 {
		if other := u.importInto(t, "orders"); other.Code != http.StatusCreated {
			t.Fatalf("another table, %d: %d %s", i, other.Code, other.Body)
		}
	}
	if again := u.importInto(t, "people"); again.Code != http.StatusConflict {
		t.Fatalf("after newer imports: %d %s", again.Code, again.Body)
	}
}

func TestImport_ASettledImportFreesItsTable(t *testing.T) {
	cases := map[string]struct {
		status  string
		err     error
		age     time.Duration
		want    importrun.Status
		outcome string
	}{
		"committed":                       {status: "committed", age: 2 * time.Minute, want: importrun.Completed, outcome: "imported"},
		"rolled back":                     {status: "aborted", age: 2 * time.Minute, want: importrun.Failed, outcome: "refused"},
		"a database that never answers":   {err: errors.New("down"), age: 2 * time.Hour, want: importrun.Unknown, outcome: "unknown"},
		"a transaction it forgot about":   {age: 2 * time.Hour, want: importrun.Unknown, outcome: "unknown"},
		"a transaction that never closes": {status: "in progress", age: 2 * time.Hour, want: importrun.Unknown, outcome: "unknown"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			u := lostImport(t)
			u.probe.status, u.probe.err = tc.status, tc.err
			u.reap(t, tc.age)
			u.assertSettled(t, tc.want, tc.outcome)
		})
	}
}

// assertSettled reads the settled run, its correcting audit entry and announcement, and imports into the table again.
func (u *unsettled) assertSettled(t *testing.T, want importrun.Status, outcome string) {
	t.Helper()
	kept := u.kept(t)
	if kept.Status != want || !kept.Checking {
		t.Fatalf("settled %+v", kept)
	}
	if want == importrun.Unknown && !strings.Contains(kept.Error, "Check the table") {
		t.Fatalf("says %q", kept.Error)
	}
	if got := u.lastAudit(t); got["outcome"] != outcome {
		t.Fatalf("audit says %v", got)
	}
	if announced := len(u.announced) == 1; announced != (want == importrun.Completed) {
		t.Fatalf("announced %v", announced)
	}
	if rec := u.importInto(t, "people"); rec.Code != http.StatusCreated {
		t.Fatalf("after it settled: %d %s", rec.Code, rec.Body)
	}
}

// The answer is lost but the database can say at once: the import is done, and the entry that said refused is corrected.
func TestImport_ACommitFoundAtOnceCorrectsTheAuditAndAnnounces(t *testing.T) {
	f := newImportFixture(t)
	f.handler.target = &lostTarget{lost: true}
	f.handler.SetRuns(importrun.NewMemoryStore(), &statusProbe{status: "committed"})
	announced := make(chan string, 1)
	f.handler.SetAnnouncer(func(_ context.Context, projectID string) { announced <- projectID })
	rec := f.do(importRequest(t, validImportOptions, "name,age\nann,31\n"))
	if rec.Code != http.StatusCreated || strings.Contains(rec.Body.String(), `"rows"`) {
		t.Fatalf("answer %d %s", rec.Code, rec.Body)
	}
	if last := f.audit.entries[len(f.audit.entries)-1]; !strings.Contains(last.Details, `"outcome":"imported"`) || len(announced) != 1 {
		t.Fatalf("audit %s, announced %d", last.Details, len(announced))
	}
}

type deafRuns struct{ *importrun.MemoryStore }

func (deafRuns) Unsettled(context.Context, string, string, string) (bool, error) {
	return false, errors.New("platform database away")
}

func TestImport_AnUnreadableRunListRefusesTheImport(t *testing.T) {
	f := newImportFixture(t)
	f.handler.SetRuns(deafRuns{importrun.NewMemoryStore()}, nil)
	rec := f.do(importRequest(t, validImportOptions, "name,age\nann,31\n"))
	if rec.Code != http.StatusServiceUnavailable || f.target.calls != 0 {
		t.Fatalf("answer %d %s, loads %d", rec.Code, rec.Body, f.target.calls)
	}
}

// Who asked and from where are kept for the audit entry, and are not part of what a run answers.
func TestImport_ARunDoesNotAnswerWhoStartedIt(t *testing.T) {
	u := lostImport(t)
	if kept := u.kept(t); kept.UserID != "user-42" {
		t.Fatalf("kept %+v", kept)
	}
	public, _ := json.Marshal(u.kept(t).Public())
	if strings.Contains(string(public), "user-42") || strings.Contains(string(public), "userId") || strings.Contains(string(public), "clientIp") {
		t.Fatalf("public %s", public)
	}
}

func importAudits(t *testing.T, f *importFixture) []map[string]any {
	t.Helper()
	details := make([]map[string]any, len(f.audit.entries))
	for i, entry := range f.audit.entries {
		if err := json.Unmarshal([]byte(entry.Details), &details[i]); err != nil {
			t.Fatal(err)
		}
	}
	return details
}

// Nothing is known when the request's entry is written, so it says so, and both entries name the run.
func TestImport_AnUnconfirmedImportIsAuditedAsUnconfirmedUnderItsRun(t *testing.T) {
	u := lostImport(t)
	u.probe.status, u.probe.err = "committed", nil
	u.reap(t, 2*time.Minute)
	got := importAudits(t, u.importFixture)
	if len(got) != 2 || got[0]["outcome"] != "unconfirmed" || got[1]["outcome"] != "imported" {
		t.Fatalf("audit %v", got)
	}
	if got[0]["run"] != u.run.ID || got[1]["run"] != u.run.ID {
		t.Fatalf("run %s: %v", u.run.ID, got)
	}
}

// A lost answer found rolled back at once is settled in the request, and its "unconfirmed" still gets an end.
func TestImport_ALostAnswerFoundRolledBackCorrectsTheAudit(t *testing.T) {
	f := newImportFixture(t)
	f.handler.target = &lostTarget{lost: true}
	f.handler.SetRuns(importrun.NewMemoryStore(), &statusProbe{status: "aborted"})
	f.do(importRequest(t, validImportOptions, "name,age\nann,31\n"))
	got := importAudits(t, f)
	if len(got) != 2 || got[0]["outcome"] != "unconfirmed" || got[1]["outcome"] != "refused" || got[0]["run"] != got[1]["run"] || got[0]["run"] == "" {
		t.Fatalf("audit %v", got)
	}
}
