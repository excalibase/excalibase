package scheduler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
)

// EXC-1368: a registry that cannot answer is not a registry that said no.

// putBack is the write that leaves a task for later without spending an attempt.
const putBack = `SET status = 'pending', claimed_at = NULL`

func TestWorker_ATaskThatCouldNotBeJudgedWaitsAndKeepsItsAttempts(t *testing.T) {
	sent := 0
	for name, c := range map[string]struct {
		functions FunctionChecker
		invoke    error
	}{
		"registry unreadable": {functions: knownFunctions{err: errors.New("dial tcp: refused")}},
		"invoker could not read": {functions: knownFunctions{modules: map[string]bool{"proj_a/jobs": true}},
			invoke: fmt.Errorf("resolve runtime: %w", ErrNotJudged)},
	} {
		db, mock, err := sqlmock.New()
		if err != nil {
			t.Fatalf("sqlmock: %v", err)
		}
		expectOneDueRow(mock)
		mock.ExpectExec(putBack).WithArgs("task1", waitingForPlatform, sqlmock.AnyArg()).
			WillReturnResult(sqlmock.NewResult(0, 1))
		w := NewWorker(WorkerConfig{DB: db, ProjectID: "proj_a", Functions: c.functions,
			Invoker: funcInvoker(func(context.Context, string, string, string, json.RawMessage) error {
				sent++
				return c.invoke
			})})
		if err := w.Tick(context.Background()); err != nil {
			t.Fatalf("%s: Tick: %v", name, err)
		}
		if err := mock.ExpectationsWereMet(); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		db.Close()
	}
	if sent != 1 {
		t.Errorf("sent %d calls, want only the one whose function was known", sent)
	}
}

func TestCronRunner_AnUnreadableRegistryAsksToBeSweptAgain(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatalf("sqlmock: %v", err)
	}
	defer db.Close()
	cronRow(mock, "jobs", "sweep")
	cr := NewCronRunner(CronRunnerConfig{DB: db, ProjectID: "proj_a", Logger: quietLogger(),
		Functions: knownFunctions{err: errors.New("dial tcp: refused")}})
	sweep, err := cr.Sweep(context.Background())
	if err != nil || sweep.Failures != 1 {
		t.Fatalf("sweep %+v, err %v: want one job to look at again", sweep, err)
	}
}
