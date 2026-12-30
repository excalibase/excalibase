package scheduler

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strings"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
)

// EXC-1368: one record that cannot be read holds back its own work and no other.

type oneBadRecord struct{}

func (oneBadRecord) HasFunction(_, module string) (bool, error) {
	if module == "broken" {
		return false, fmt.Errorf("%w (*json.UnmarshalTypeError)", ErrRecordUnreadable)
	}
	return true, nil
}

func expectClaimedModules(mock sqlmock.Sqlmock, modules ...string) {
	mock.ExpectBegin()
	mock.ExpectExec("claimed_at < now").WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec("SET status = 'failed'").WillReturnResult(sqlmock.NewResult(0, 0))
	rows := sqlmock.NewRows([]string{"id", "project_id", "module_name", "export_name", "args", "attempts"})
	for i, module := range modules {
		rows.AddRow(fmt.Sprint("t", i), "proj_a", module, "send", []byte(`{}`), 0)
	}
	mock.ExpectQuery("SELECT id").WillReturnRows(rows)
	mock.ExpectExec("SET status = 'running'").WillReturnResult(sqlmock.NewResult(0, int64(len(modules))))
	mock.ExpectCommit()
}

func TestWorker_AnUnreadableRecordHoldsBackOnlyItsOwnTask(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatalf("sqlmock: %v", err)
	}
	defer db.Close()
	mock.MatchExpectationsInOrder(false)
	sent := make(chan string, 16)
	logged := &bytes.Buffer{}
	w := NewWorker(WorkerConfig{DB: db, ProjectID: "proj_a", Functions: oneBadRecord{}, Logger: log.New(logged, "", 0),
		Invoker: funcInvoker(func(_ context.Context, _, module, _ string, _ json.RawMessage) error {
			sent <- module
			return nil
		})})
	for round := range 3 {
		expectClaimedModules(mock, "before", "broken", "behind")
		mock.ExpectExec(putBack).WithArgs("t1", waitingForPlatform, notJudgedDelaySeconds).WillReturnResult(sqlmock.NewResult(0, 1))
		for range 2 {
			mock.ExpectExec("SET status = 'completed'").WillReturnResult(sqlmock.NewResult(0, 1))
		}
		if err := w.Tick(context.Background()); err != nil {
			t.Fatalf("round %d: Tick: %v", round, err)
		}
		if len(sent) != 2 {
			t.Fatalf("round %d: sent %d tasks, want the one before and the one behind", round, len(sent))
		}
		<-sent
		<-sent
		if err := mock.ExpectationsWereMet(); err != nil {
			t.Fatalf("round %d: %v", round, err)
		}
	}
	if line := logged.String(); !strings.Contains(line, "proj_a") || !strings.Contains(line, "broken") {
		t.Errorf("the log must name the project and the function: %q", line)
	}
}

func TestCronRunner_AnUnreadableRecordHoldsBackOnlyItsOwnJob(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatalf("sqlmock: %v", err)
	}
	defer db.Close()
	logged := &bytes.Buffer{}
	cr := NewCronRunner(CronRunnerConfig{DB: db, ProjectID: "proj_a", Functions: oneBadRecord{}, Logger: log.New(logged, "", 0)})
	for round := range 3 {
		rows := sqlmock.NewRows([]string{"name", "project_id", "module_name", "export_name", "args", "schedule", "last_enqueued_at"})
		for _, job := range [][2]string{{"a", "before"}, {"b", "broken"}, {"c", "behind"}} {
			rows.AddRow(job[0], "proj_a", job[1], "sweep", []byte(`{}`), []byte(`{"kind":"interval","minutes":1}`), nil)
		}
		mock.ExpectQuery(".").WillReturnRows(rows)
		for range 2 {
			mock.ExpectBegin().WillReturnError(errors.New("enqueue reached"))
		}
		sweep, err := cr.Sweep(context.Background())
		// Both good jobs reach their enqueue (which fails here); the bad one is not a failure of the walk.
		if err != nil || sweep.Failures != 2 || sweep.Next.IsZero() {
			t.Fatalf("round %d: sweep %+v, err %v", round, sweep, err)
		}
		if err := mock.ExpectationsWereMet(); err != nil {
			t.Fatalf("round %d: %v", round, err)
		}
	}
	if line := logged.String(); !strings.Contains(line, "proj_a") || !strings.Contains(line, "broken") {
		t.Errorf("the log must name the project and the function: %q", line)
	}
}
