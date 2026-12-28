package scheduler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
)

// EXC-1368: the platform stopped answering while a batch was being judged.

type silentRegistry struct{ reads *int }

func (s silentRegistry) HasFunction(string, string) (bool, error) {
	*s.reads++
	time.Sleep(50 * time.Millisecond)
	return false, errors.New("read not answered")
}

func expectClaimed(mock sqlmock.Sqlmock, count int) {
	mock.ExpectBegin()
	mock.ExpectExec("claimed_at < now").WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec("SET status = 'failed'").WillReturnResult(sqlmock.NewResult(0, 0))
	rows := sqlmock.NewRows([]string{"id", "project_id", "module_name", "export_name", "args", "attempts"})
	for i := range count {
		rows.AddRow(fmt.Sprint("t", i), "proj_a", "jobs", "send", []byte(`{}`), 0)
	}
	mock.ExpectQuery("SELECT id").WillReturnRows(rows)
	mock.ExpectExec("SET status = 'running'").WillReturnResult(sqlmock.NewResult(0, int64(count)))
	mock.ExpectCommit()
}

// One unanswered read is enough: the rest waits too, so a project's batch of 32
// does not use up the sweep every other project shares.
func TestWorker_AnUnreadableRegistryIsAskedOnceAndTheBatchWaits(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatalf("sqlmock: %v", err)
	}
	defer db.Close()
	expectClaimed(mock, 32)
	for i := range 32 {
		mock.ExpectExec(putBack).WithArgs(fmt.Sprint("t", i), waitingForPlatform, 10).WillReturnResult(sqlmock.NewResult(0, 1))
	}
	reads := 0
	w := NewWorker(WorkerConfig{DB: db, ProjectID: "proj_a", Functions: silentRegistry{&reads}, Logger: quietLogger(),
		Invoker: funcInvoker(func(context.Context, string, string, string, json.RawMessage) error {
			t.Error("sent a task that was never judged")
			return nil
		})})
	begun := time.Now()
	if err := w.Tick(context.Background()); err != nil {
		t.Fatalf("Tick: %v", err)
	}
	if reads != 1 || time.Since(begun) > time.Second {
		t.Errorf("%d reads in %s, want one", reads, time.Since(begun))
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Error(err)
	}
}

// A tenant database with no room cannot take the row back: the others are still
// tried, and the claim lease returns this one later.
func TestWorker_APutBackThatCannotBeWrittenDoesNotStopTheRest(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatalf("sqlmock: %v", err)
	}
	defer db.Close()
	expectClaimed(mock, 2)
	mock.ExpectExec(putBack).WillReturnError(errors.New("could not extend file: No space left on device"))
	mock.ExpectExec(putBack).WillReturnResult(sqlmock.NewResult(0, 1))
	reads := 0
	w := NewWorker(WorkerConfig{DB: db, ProjectID: "proj_a", Functions: silentRegistry{&reads}, Logger: quietLogger(),
		Invoker: funcInvoker(func(context.Context, string, string, string, json.RawMessage) error { return nil })})
	if err := w.Tick(context.Background()); err != nil {
		t.Fatalf("Tick: %v", err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Error(err)
	}
}

func TestCronRunner_AnUnreadableRegistryIsAskedOnceASweep(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatalf("sqlmock: %v", err)
	}
	defer db.Close()
	rows := sqlmock.NewRows([]string{"name", "project_id", "module_name", "export_name", "args", "schedule", "last_enqueued_at"})
	for i := range 32 {
		rows.AddRow(fmt.Sprint("job", i), "proj_a", "jobs", "sweep", []byte(`{}`), []byte(`{}`), nil)
	}
	mock.ExpectQuery(".").WillReturnRows(rows)
	reads := 0
	cr := NewCronRunner(CronRunnerConfig{DB: db, ProjectID: "proj_a", Logger: quietLogger(), Functions: silentRegistry{&reads}})
	sweep, err := cr.Sweep(context.Background())
	if err != nil || sweep.Failures != 1 || reads != 1 {
		t.Fatalf("sweep %+v after %d reads, err %v: want one read and one job to look at again", sweep, reads, err)
	}
}
