package service

import (
	"context"
	"database/sql/driver"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/schema"
)

func assertMayBeApplied(t *testing.T, record domain.MigrationRecord) {
	t.Helper()
	message := record.ErrorMessage
	if record.Status != migrationStatusFailed || !record.OutcomeUnknown || record.Output != message {
		t.Errorf("record = %+v", record)
	}
	if !strings.Contains(message, "may or may not have been applied") || !strings.Contains(message, "look at your schema") {
		t.Errorf("message %q", message)
	}
	if strings.Contains(message, "rolled back") || strings.Contains(message, "nothing was applied") {
		t.Errorf("message %q claims an outcome nobody knows", message)
	}
}

// EXC-1297: when the answer to COMMIT is lost, neither the customer nor the history may say nothing was applied,
// and the version must not run a second time by itself.
func TestMigrationRun_ALostCommitAnswerIsNotCalledRolledBackAndDoesNotRunAgain(t *testing.T) {
	env := newAsyncEnv(t)
	env.svc.ask = (&databaseSays{}).ask
	rec, err := env.apply("V1", "INSERT INTO t VALUES (1)", true)
	if err != nil {
		t.Fatal(err)
	}
	env.session(t).finish <- &schema.CommitUnknownError{Cause: driver.ErrBadConn}
	awaitCondition(t, "the record to be settled", func() bool { return env.record(rec.ID).Status != migrationStatusRunning })
	assertMayBeApplied(t, env.record(rec.ID))

	_, err = env.apply("V1", "INSERT INTO t VALUES (1)", true)

	if !errors.Is(err, ErrMigrationOutcomeUnknown) {
		t.Fatalf("a second run of the version: err = %v", err)
	}
	select {
	case <-env.session(t).started:
		t.Fatal("the script ran a second time")
	case <-time.After(50 * time.Millisecond):
	}
}

func TestMigrationRun_ALostCommitAnswerAfterLostContactSaysBoth(t *testing.T) {
	env := newAsyncEnv(t)
	env.history.table = &heartbeatFails{MigrationHistoryStore: env.table}
	env.svc.heartbeatEvery = 5 * time.Millisecond
	session := newFakeSession()
	session.stopped = &schema.CommitUnknownError{Cause: driver.ErrBadConn}
	env.svc.open = func(context.Context, *domain.DatabaseInstance) (migrationSession, error) { return session, nil }
	rec, err := env.apply("V1", "SELECT 1", true)
	if err != nil {
		t.Fatal(err)
	}
	awaitCondition(t, "the record to be settled", func() bool { return env.record(rec.ID).Status != migrationStatusRunning })

	assertMayBeApplied(t, env.record(rec.ID))
	if !strings.Contains(env.record(rec.ID).ErrorMessage, "lost contact") {
		t.Errorf("message %q", env.record(rec.ID).ErrorMessage)
	}
}

var lostRef = schema.TransactionRef{ID: "742", Database: "cluster/00000001/5"}

// databaseSays answers what happened to a transaction, and notes what it was asked about.
type databaseSays struct {
	outcome atomic.Int32
	asked   atomic.Value
}

func (d *databaseSays) ask(_ context.Context, _ *domain.DatabaseInstance, ref schema.TransactionRef) schema.TransactionOutcome {
	d.asked.Store(ref)
	return schema.TransactionOutcome(d.outcome.Load())
}

// unknownRun is a V1 whose COMMIT got no answer the database could yet explain.
func unknownRun(t *testing.T) (*asyncEnv, *databaseSays, string) {
	t.Helper()
	env := newAsyncEnv(t)
	database := &databaseSays{}
	env.svc.ask = database.ask
	rec, err := env.apply("V1", "INSERT INTO t VALUES (1)", true)
	if err != nil {
		t.Fatal(err)
	}
	env.session(t).finish <- &schema.CommitUnknownError{Cause: driver.ErrBadConn, Transaction: lostRef}
	awaitCondition(t, "the record to be settled", func() bool { return env.record(rec.ID).Status != migrationStatusRunning })
	return env, database, rec.ID
}

func plannedState(t *testing.T, env *asyncEnv) string {
	t.Helper()
	plan, err := env.svc.PlanMigrations(context.Background(), asyncProject, []domain.MigrationRequest{{Version: "V1", SQL: "INSERT INTO t VALUES (1)"}})
	if err != nil {
		t.Fatal(err)
	}
	return plan[0].State
}

// assertExplained is what an answer of the database writes on the record.
func assertExplained(t *testing.T, record domain.MigrationRecord, outcome schema.TransactionOutcome) {
	t.Helper()
	if outcome == schema.TransactionCommitted && (record.ErrorMessage != "" || record.AppliedAt == nil) {
		t.Errorf("committed record %+v", record)
	}
	if outcome == schema.TransactionAborted && !strings.Contains(record.ErrorMessage, "Nothing was applied") {
		t.Errorf("rolled back record says %q", record.ErrorMessage)
	}
}

func TestUnknownRun_ThePlanAsksTheDatabaseAndSettlesTheRecord(t *testing.T) {
	for _, tc := range []struct {
		name, state, status string
		outcome             schema.TransactionOutcome
	}{
		{"it cannot say", domain.MigrationOutcomeUnknown, migrationStatusFailed, schema.TransactionUnknown},
		{"it committed", domain.MigrationApplied, migrationStatusApplied, schema.TransactionCommitted},
		{"it rolled back", domain.MigrationPending, migrationStatusFailed, schema.TransactionAborted},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env, database, id := unknownRun(t)
			database.outcome.Store(int32(tc.outcome))

			state := plannedState(t, env)

			record := env.record(id)
			if state != tc.state || record.Status != tc.status || record.OutcomeUnknown != (tc.outcome == schema.TransactionUnknown) {
				t.Errorf("state %q, record %+v", state, record)
			}
			if database.asked.Load() != lostRef {
				t.Errorf("asked about %+v", database.asked.Load())
			}
			assertExplained(t, record, tc.outcome)
		})
	}
}

func TestUnknownRun_ARunOfTheVersionAsksTheDatabaseFirst(t *testing.T) {
	env, database, id := unknownRun(t)
	database.outcome.Store(int32(schema.TransactionCommitted))
	if _, err := env.apply("V1", "INSERT INTO t VALUES (1)", true); !errors.Is(err, ErrMigrationApplied) {
		t.Fatalf("a committed version: err = %v", err)
	}
	if env.record(id).Status != migrationStatusApplied {
		t.Errorf("record %+v", env.record(id))
	}

	env, database, id = unknownRun(t)
	database.outcome.Store(int32(schema.TransactionAborted))
	again, err := env.apply("V1", "INSERT INTO t VALUES (1)", true)
	if err != nil {
		t.Fatalf("a rolled back version must run again: %v", err)
	}
	env.session(t).finish <- nil
	awaitCondition(t, "the second run to end", func() bool { return env.record(again.ID).Status == migrationStatusApplied })
	if env.record(id).OutcomeUnknown {
		t.Errorf("first record %+v", env.record(id))
	}
}

// The id of a transaction means nothing in the database a copy of the history belongs to.
func TestUnknownRun_ACopyOfTheHistoryDropsTheTransactionID(t *testing.T) {
	env, _, id := unknownRun(t)

	if err := env.history.CopyMigrationHistory(context.Background(), asyncProject, "copy"); err != nil {
		t.Fatal(err)
	}

	copied, err := env.history.Get(context.Background(), "copy", id)
	if err != nil || copied == nil || !copied.OutcomeUnknown || copied.TransactionID != "" || copied.TransactionDatabase != "" {
		t.Fatalf("copied = %+v, %v", copied, err)
	}
}

// A lost answer the database has since explained as rolled back is said as that.
func TestMigrationRun_ACommitTheDatabaseSaysRolledBackSaysNothingWasApplied(t *testing.T) {
	env := newAsyncEnv(t)
	rec, err := env.apply("V1", "SELECT 1", true)
	if err != nil {
		t.Fatal(err)
	}
	env.session(t).finish <- &schema.CommitRolledBackError{Cause: driver.ErrBadConn}
	awaitCondition(t, "the record to be settled", func() bool { return env.record(rec.ID).Status != migrationStatusRunning })

	got := env.record(rec.ID)
	if got.OutcomeUnknown || !strings.Contains(got.ErrorMessage, "Nothing was applied") || strings.Contains(got.ErrorMessage, "bad connection") {
		t.Errorf("record %+v", got)
	}
}

type resolveFails struct{ MigrationHistoryStore }

func (resolveFails) Resolve(context.Context, domain.MigrationRecord) (bool, error) {
	return false, errors.New("the platform database is away")
}

// What the database said but the history could not keep must not let the plan or a run go on as if nothing was known.
func TestUnknownRun_AnAnswerThatCannotBeSavedRefusesThePlanAndTheRun(t *testing.T) {
	env, database, _ := unknownRun(t)
	database.outcome.Store(int32(schema.TransactionAborted))
	env.history.table = resolveFails{env.table}

	_, planErr := env.svc.PlanMigrations(context.Background(), asyncProject, []domain.MigrationRequest{{Version: "V1", SQL: "SELECT 1"}})
	_, runErr := env.apply("V1", "INSERT INTO t VALUES (1)", true)

	if planErr == nil || runErr == nil {
		t.Fatalf("plan %v, run %v", planErr, runErr)
	}
}

// A copy cannot ask about a run of the database it was copied from, so it is not told to try again.
func TestRefuseRepeat_AnUnexplainedRunThatCannotBeAskedAboutDoesNotSayTryAgain(t *testing.T) {
	record := domain.MigrationRecord{Version: "V1", Status: migrationStatusFailed, OutcomeUnknown: true}
	request := domain.MigrationRequest{Version: "V1", SQL: "SELECT 1"}

	copied := refuseRepeat([]domain.MigrationRecord{record}, request)
	record.TransactionID = "742"
	askable := refuseRepeat([]domain.MigrationRecord{record}, request)

	if !errors.Is(copied, ErrMigrationOutcomeUnknown) || strings.Contains(copied.Error(), "Try again") ||
		!strings.Contains(copied.Error(), "new version") || !strings.Contains(copied.Error(), "V1") {
		t.Errorf("copy: %v", copied)
	}
	if !errors.Is(askable, ErrMigrationOutcomeUnknown) || !strings.Contains(askable.Error(), "Try again later") {
		t.Errorf("askable: %v", askable)
	}
}
