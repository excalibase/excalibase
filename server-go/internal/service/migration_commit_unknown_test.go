package service

import (
	"context"
	"database/sql/driver"
	"errors"
	"strings"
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
	if !strings.Contains(message, "may have been applied") || !strings.Contains(message, "Check your schema") {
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
