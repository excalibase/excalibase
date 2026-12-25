package service

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

const (
	panicText    = "secret detail of the panic"
	crashedStart = "The migration was stopped by an internal error. "
)

// panicking is a session whose Exec or Close panics.
type panicking struct {
	*fakeSession
	inExec, inClose bool
}

func (p panicking) Exec(ctx context.Context, req domain.MigrationRequest, limit time.Duration, save saveTransaction) error {
	if p.inExec {
		panic(panicText)
	}
	return p.fakeSession.Exec(ctx, req, limit, save)
}

func (p panicking) Close() {
	p.fakeSession.Close()
	if p.inClose {
		panic(panicText)
	}
}

// openPanicking makes the first session of env panic where told; the sessions after it are sound.
func openPanicking(env *asyncEnv, inExec, inClose bool) *fakeSession {
	first := newFakeSession()
	sound := env.svc.open
	var opened atomic.Int32
	env.svc.open = func(ctx context.Context, inst *domain.DatabaseInstance) (migrationSession, error) {
		if opened.Add(1) == 1 {
			return panicking{fakeSession: first, inExec: inExec, inClose: inClose}, nil
		}
		return sound(ctx, inst)
	}
	return first
}

// assertReleasedOnce is the lock, the slot and the shutdown wait given back, and the project free for the next run.
func assertReleasedOnce(t *testing.T, env *asyncEnv, session *fakeSession) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if !env.svc.WaitForRuns(ctx) {
		t.Fatal("the run never ended")
	}
	if session.closed.Load() != 1 || env.svc.runningCount() != 0 {
		t.Fatalf("lock released %d times, %d slots held", session.closed.Load(), env.svc.runningCount())
	}
	next, err := env.apply("V2", "SELECT 2", true)
	if err != nil {
		t.Fatalf("the next migration of the project: %v", err)
	}
	env.session(t).finish <- nil
	awaitCondition(t, "the next migration to apply", func() bool { return env.record(next.ID).Status == migrationStatusApplied })
}

func assertCrashed(t *testing.T, rec domain.MigrationRecord, outcome string) {
	t.Helper()
	if rec.Status != migrationStatusFailed || rec.ErrorMessage != crashedStart+outcome || rec.Output != rec.ErrorMessage || rec.AppliedAt != nil {
		t.Fatalf("record %+v, want FAILED %q", rec, crashedStart+outcome)
	}
}

// A panic in a background run must not end the process: the run is recorded FAILED in our own words.
func TestMigrationRun_APanickingScriptRunIsRecordedFailed(t *testing.T) {
	for name, c := range map[string]struct{ version, outcome string }{
		"versioned":   {"V1", interruptedRolledBack},
		"unversioned": {"", interruptedPartial},
	} {
		t.Run(name, func(t *testing.T) {
			env := newAsyncEnv(t)
			session := openPanicking(env, true, false)
			rec, err := env.apply(c.version, "SELECT 1", false)
			if err != nil {
				t.Fatal(err)
			}
			assertCrashed(t, *rec, c.outcome)
			assertCrashed(t, env.record(rec.ID), c.outcome)
			if strings.Contains(env.record(rec.ID).ErrorMessage, panicText) {
				t.Fatal("the panic's text reached the customer")
			}
			assertReleasedOnce(t, env, session)
		})
	}
}

// panicsOnFirstSettle panics when the run first saves its result, after the script has run.
type panicsOnFirstSettle struct {
	MigrationHistoryStore
	calls atomic.Int32
}

func (p *panicsOnFirstSettle) Settle(ctx context.Context, record domain.MigrationRecord) (bool, error) {
	if p.calls.Add(1) == 1 {
		panic(panicText)
	}
	return p.MigrationHistoryStore.Settle(ctx, record)
}

// A script that had committed when the panic came was not rolled back, and the record must not say so.
func TestMigrationRun_APanicAfterTheScriptRanClaimsNoRollback(t *testing.T) {
	env := newAsyncEnv(t)
	env.history.table = &panicsOnFirstSettle{MigrationHistoryStore: env.table}
	rec, err := env.apply("V1", "SELECT 1", true)
	if err != nil {
		t.Fatal(err)
	}
	session := env.session(t)
	session.finish <- nil
	awaitCondition(t, "the record to be settled", func() bool { return env.record(rec.ID).Status != migrationStatusRunning })
	assertCrashed(t, env.record(rec.ID), interruptedPartial)
	assertReleasedOnce(t, env, session)
}

// panicsOnEverySettle stands for a store that cannot save even the crash record.
type panicsOnEverySettle struct{ MigrationHistoryStore }

func (panicsOnEverySettle) Settle(context.Context, domain.MigrationRecord) (bool, error) {
	panic(panicText)
}

// A crash record that cannot be saved stays RUNNING for the reaper; the lock and the slot still come back.
func TestMigrationRun_APanicWhileSavingTheCrashStillReleases(t *testing.T) {
	env := newAsyncEnv(t)
	env.history.table = panicsOnEverySettle{env.table}
	session := openPanicking(env, true, false)
	rec, err := env.apply("V1", "SELECT 1", false)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if !env.svc.WaitForRuns(ctx) || session.closed.Load() != 1 || env.svc.runningCount() != 0 {
		t.Fatalf("not released: closed %d, slots %d", session.closed.Load(), env.svc.runningCount())
	}
	if rec.Status != migrationStatusFailed {
		t.Fatalf("the waiting request was told %+v", rec)
	}
}

func TestMigrationRun_APanicReleasingTheLockStillFreesTheSlot(t *testing.T) {
	env := newAsyncEnv(t)
	session := openPanicking(env, false, true)
	session.finish <- nil
	rec, err := env.apply("V1", "SELECT 1", false)
	if err != nil || rec.Status != migrationStatusApplied {
		t.Fatalf("%+v, %v", rec, err)
	}
	assertReleasedOnce(t, env, session)
}

type panicsOnHeartbeat struct{ MigrationHistoryStore }

func (panicsOnHeartbeat) Heartbeat(context.Context, string, string, time.Time) (bool, error) {
	panic(panicText)
}

// A run that cannot prove it is alive stops its statement, as after two failed writes.
func TestMigrationRun_APanickingHeartbeatStopsTheRunAndNotTheProcess(t *testing.T) {
	env := newAsyncEnv(t)
	env.history.table = panicsOnHeartbeat{env.table}
	env.svc.heartbeatEvery = 5 * time.Millisecond
	rec, _ := env.apply("V1", "SELECT pg_sleep(100)", true)
	session := env.session(t)
	awaitCondition(t, "the run to stop", func() bool { return env.record(rec.ID).Status == migrationStatusFailed })
	if msg := env.record(rec.ID).ErrorMessage; !strings.Contains(msg, "lost contact") || strings.Contains(msg, panicText) {
		t.Fatalf("message %q", msg)
	}
	awaitCondition(t, "the lock to be released", func() bool { return session.closed.Load() == 1 })
}
