package handler

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"sync"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/excalibase/provisioning-poc/internal/edgefn"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

type wake struct {
	kind, project string
	due           time.Time
}

type wakes struct {
	mu   sync.Mutex
	list []wake
	err  error
}

func (w *wakes) notify(_ context.Context, kind, projectID string, due time.Time) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.list = append(w.list, wake{kind, projectID, due})
	return w.err
}

func (w *wakes) all() []wake {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]wake(nil), w.list...)
}

func scheduleDB(t *testing.T, cancelOnly bool) *sql.DB {
	t.Helper()
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	mock.ExpectBegin()
	if !cancelOnly {
		mock.ExpectQuery(regexp.QuoteMeta("octet_length(($1::jsonb)::text)")).
			WillReturnRows(sqlmock.NewRows([]string{"too_large"}).AddRow(false))
	}
	mock.ExpectExec(regexp.QuoteMeta("excalibase_scheduled_functions")).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()
	return db
}

func TestAScheduledTaskWakesTheTaskRowAtItsDueTime(t *testing.T) {
	h, r := schedulerRouteHandler(t, scheduleDB(t, false))
	got := &wakes{}
	h.SetDueNotifier(got.notify)
	token := edgefn.DeriveRuntimeSecret(schedulerTestMaster, "proj_a")
	if w := postSchedule(r, "proj_a", token, oneSchedule); w.Code != http.StatusNoContent {
		t.Fatalf("status %d: %s", w.Code, w.Body.String())
	}
	want := []wake{{storage.DueFunctionTasks, "proj_a", time.UnixMilli(1700000000000).UTC()}}
	if list := got.all(); len(list) != 1 || list[0].kind != want[0].kind || list[0].project != want[0].project || !list[0].due.Equal(want[0].due) {
		t.Fatalf("woke %+v, want %+v", list, want)
	}
}

func TestSeveralTasksWakeTheRowAtTheEarliestOfThem(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	mock.ExpectBegin()
	for range 2 {
		mock.ExpectQuery("octet_length").WillReturnRows(sqlmock.NewRows([]string{"x"}).AddRow(false))
		mock.ExpectExec("excalibase_scheduled_functions").WillReturnResult(sqlmock.NewResult(0, 1))
	}
	mock.ExpectCommit()
	h, r := schedulerRouteHandler(t, db)
	got := &wakes{}
	h.SetDueNotifier(got.notify)
	body := `{"ops":[` +
		`{"op":"schedule","id":"b","moduleName":"jobs","exportName":"send","args":{},"scheduledForMs":2000},` +
		`{"op":"schedule","id":"a","moduleName":"jobs","exportName":"send","args":{},"scheduledForMs":1000}]}`
	if w := postSchedule(r, "proj_a", edgefn.DeriveRuntimeSecret(schedulerTestMaster, "proj_a"), body); w.Code != http.StatusNoContent {
		t.Fatalf("status %d", w.Code)
	}
	if list := got.all(); len(list) != 1 || !list[0].due.Equal(time.UnixMilli(1000).UTC()) {
		t.Fatalf("woke %+v, want one wake at the earliest due time", list)
	}
}

func TestACancelOnlyRequestWakesNothing(t *testing.T) {
	h, r := schedulerRouteHandler(t, scheduleDB(t, true))
	got := &wakes{}
	h.SetDueNotifier(got.notify)
	token := edgefn.DeriveRuntimeSecret(schedulerTestMaster, "proj_a")
	if w := postSchedule(r, "proj_a", token, `{"ops":[{"op":"cancel","id":"abc"}]}`); w.Code != http.StatusNoContent {
		t.Fatalf("status %d", w.Code)
	}
	if list := got.all(); len(list) != 0 {
		t.Fatalf("woke %+v", list)
	}
}

// The tasks are committed in the project's database by then; a failed wake is
// covered by the safety interval and must not turn into an error the runtime
// retries or a customer sees.
func TestAFailedWakeDoesNotFailTheCall(t *testing.T) {
	h, r := schedulerRouteHandler(t, scheduleDB(t, false))
	h.SetDueNotifier((&wakes{err: errors.New("platform db down")}).notify)
	token := edgefn.DeriveRuntimeSecret(schedulerTestMaster, "proj_a")
	if w := postSchedule(r, "proj_a", token, oneSchedule); w.Code != http.StatusNoContent {
		t.Fatalf("status %d: %s", w.Code, w.Body.String())
	}
}

func TestADeployWithCronJobsWakesTheCronRowOnlyAfterTheCommit(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	mock.ExpectBegin()
	mock.ExpectExec(".*").WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec(".*").WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()
	h := &FunctionHandler{schedulerDBFn: func(context.Context, string) (*sql.DB, error) { return db, nil }}
	got := &wakes{}
	h.SetDueNotifier(got.notify)
	jobs := json.RawMessage(`[{"name":"nightly","fnRef":{"moduleName":"jobs","exportName":"run"},"args":{},"schedule":{"kind":"daily","hourUTC":3,"minuteUTC":0}}]`)
	_, commit, err := h.beginCronSync(context.Background(), "proj_a", "fn", jobs)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.all()) != 0 {
		t.Fatal("the cron row was woken before the deploy committed")
	}
	if err := commit(); err != nil {
		t.Fatal(err)
	}
	if list := got.all(); len(list) != 1 || list[0].kind != storage.DueFunctionCron || list[0].project != "proj_a" {
		t.Fatalf("woke %+v, want the cron row of proj_a", list)
	}
}

func TestAWakeSurvivesTheRequestThatCausedItBeingCancelled(t *testing.T) {
	h := &FunctionHandler{}
	var sawLive bool
	h.SetDueNotifier(func(ctx context.Context, _, _ string, _ time.Time) error {
		sawLive = ctx.Err() == nil
		return nil
	})
	gone, cancel := context.WithCancel(context.Background())
	cancel()
	when := int64(1000)
	h.wakeTasks(gone, "proj_a", []scheduleOp{{Op: "schedule", ScheduledForMs: &when}})
	if !sawLive {
		t.Fatal("a client hang-up cancelled the announcement of tasks that were already committed")
	}
	sawLive = false
	h.wakeCron(gone, "proj_a", 1)
	if !sawLive {
		t.Fatal("a client hang-up cancelled the cron announcement")
	}
}
