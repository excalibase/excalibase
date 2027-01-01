package scheduler

import (
	"context"
	"encoding/json"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
)

// countingBadRecord is oneBadRecord that counts how often the bad record is asked for.
type countingBadRecord struct{ asked *atomic.Int32 }

func (c countingBadRecord) HasFunction(p, module string) (bool, error) {
	if module == "broken" {
		c.asked.Add(1)
	}
	return oneBadRecord{}.HasFunction(p, module)
}

// EXC-1389: the first task whose record cannot be read holds every due task of that function, in one write,
// and the rest of the round neither asks for the record again nor holds up the good task.
func TestWorker_AnUnreadableRecordHoldsAllItsDueTasksAtOnce(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatalf("sqlmock: %v", err)
	}
	defer db.Close()
	mock.MatchExpectationsInOrder(false)
	asked := &atomic.Int32{}
	sent := make(chan string, 8)
	w := NewWorker(WorkerConfig{DB: db, ProjectID: "proj_a", Functions: countingBadRecord{asked}, Logger: quietLogger(),
		Invoker: funcInvoker(func(_ context.Context, _, module, _ string, _ json.RawMessage) error {
			sent <- module
			return nil
		})})
	expectClaimedModules(mock, "broken", "broken", "broken", "good")
	for _, id := range []string{"t0", "t1", "t2"} {
		mock.ExpectExec(putBack).WithArgs(id, waitingForPlatform, notJudgedDelaySeconds).WillReturnResult(sqlmock.NewResult(0, 1))
	}
	mock.ExpectExec("module_name = \\$2 AND status = 'pending'").
		WithArgs("proj_a", "broken", waitingForPlatform, notJudgedDelaySeconds).WillReturnResult(sqlmock.NewResult(0, 497))
	mock.ExpectExec("SET status = 'completed'").WillReturnResult(sqlmock.NewResult(0, 1))

	if err := w.Tick(context.Background()); err != nil {
		t.Fatalf("Tick: %v", err)
	}
	if len(sent) != 1 || <-sent != "good" {
		t.Fatal("the good task must run in the same round")
	}
	if n := asked.Load(); n != 1 {
		t.Fatalf("the unreadable record was asked for %d times in one round, want 1", n)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

// A walk of the cron jobs beside a bad record asks again one minute later: not at once, not never.
func TestCronRunner_ABadRecordMakesTheWalkComeBackInOneMinute(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatalf("sqlmock: %v", err)
	}
	defer db.Close()
	now := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)
	cr := NewCronRunner(CronRunnerConfig{DB: db, ProjectID: "proj_a", Functions: oneBadRecord{}, Logger: quietLogger(),
		Now: func() time.Time { return now }})
	rows := sqlmock.NewRows([]string{"name", "project_id", "module_name", "export_name", "args", "schedule", "last_enqueued_at"}).
		AddRow("b", "proj_a", "broken", "sweep", []byte(`{}`), []byte(`{"kind":"interval","minutes":5}`), nil)
	mock.ExpectQuery(".").WillReturnRows(rows)
	sweep, err := cr.Sweep(context.Background())
	if err != nil || sweep.Failures != 0 {
		t.Fatalf("sweep %+v, err %v", sweep, err)
	}
	if want := now.Add(DefaultCronMinInterval); !sweep.Next.Equal(want) || DefaultCronMinInterval != time.Minute {
		t.Fatalf("next walk at %v, want %v", sweep.Next, want)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}
