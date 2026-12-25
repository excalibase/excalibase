package service

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/schema"
)

// committingEnv runs V1 up to the point where its transaction is saved and COMMIT is next.
func committingEnv(t *testing.T) (*asyncEnv, *fakeSession, *domain.MigrationRecord) {
	t.Helper()
	env := newAsyncEnv(t)
	session := newFakeSession()
	session.saves = &lostRef
	env.svc.open = func(context.Context, *domain.DatabaseInstance) (migrationSession, error) { return session, nil }
	env.svc.terminate = (&fakeTerminate{answer: []reapedBackend{{State: "idle in transaction"}}}).run
	rec, err := env.apply("V1", "INSERT INTO t VALUES (1)", true)
	if err != nil {
		t.Fatal(err)
	}
	return env, session, rec
}

// die makes the run's pod stop as a killed one does, and hands its record to another replica's reaper.
func (e *asyncEnv) die(t *testing.T, id string) {
	t.Helper()
	e.svc.runsMu.Lock()
	run := e.svc.runs[id]
	delete(e.svc.runs, id)
	e.svc.runsMu.Unlock()
	run.abandoned.Store(true)
	run.stopBeat()
	e.clock.Advance(5 * time.Minute)
}

func (e *asyncEnv) reap(t *testing.T, id string) domain.MigrationRecord {
	t.Helper()
	if n, err := e.svc.ReapOnce(context.Background()); err != nil || n != 1 {
		t.Fatalf("reaped %d err=%v", n, err)
	}
	return e.record(id)
}

// EXC-1297: a pod that dies at or during COMMIT leaves its transaction on the record, and only the database says
// what became of it.
func TestReaper_ARunThatDiedAtCommitSaysWhatTheDatabaseSays(t *testing.T) {
	for name, tc := range map[string]struct {
		answer          schema.TransactionOutcome
		status, message string
		unknown         bool
	}{
		"kept": {schema.TransactionCommitted, migrationStatusApplied, "", false},
		"lost": {schema.TransactionAborted, migrationStatusFailed, wantRolledBack, false},
		"cannot say": {schema.TransactionUnknown, migrationStatusFailed,
			interruptedByRestart + commitUnanswered, true},
	} {
		t.Run(name, func(t *testing.T) {
			env, session, rec := committingEnv(t)
			says := &databaseSays{}
			says.outcome.Store(int32(tc.answer))
			env.svc.ask = says.ask
			if err := <-session.saveAnswered; err != nil {
				t.Fatal(err)
			}
			env.die(t, rec.ID)

			got := env.reap(t, rec.ID)

			if got.Status != tc.status || got.ErrorMessage != tc.message || got.OutcomeUnknown != tc.unknown {
				t.Errorf("record = %+v", got)
			}
			if asked := says.asked.Load(); asked != lostRef {
				t.Errorf("asked about %v", asked)
			}
			// Only a run still unexplained keeps what names its transaction.
			if kept := got.TransactionID != ""; kept != tc.unknown {
				t.Errorf("transaction kept = %v", kept)
			}
		})
	}
}

// The owner may save its transaction while the reaper is ending its sessions.
func TestReaper_ATransactionSavedWhileTheSessionsWereEndedIsAskedAbout(t *testing.T) {
	env, _, rec := reaperEnv(t, true, 2*time.Minute)
	says := &databaseSays{}
	says.outcome.Store(int32(schema.TransactionCommitted))
	env.svc.ask = says.ask
	env.svc.terminate = func(ctx context.Context, _ *domain.DatabaseInstance, _ string) ([]reapedBackend, error) {
		_, err := env.history.SaveTransaction(ctx, asyncProject, rec.ID, lostRef)
		return []reapedBackend{{State: "active"}}, err
	}

	if got := env.reap(t, rec.ID); got.Status != migrationStatusApplied {
		t.Fatalf("record = %+v", got)
	}
}

// A release that saved no transaction may have been committing when its pod died.
func TestReaper_ARunOfAReleaseThatSavedNothingIsNotCalledRolledBack(t *testing.T) {
	env, _, rec := reaperEnv(t, true, 2*time.Minute)
	old := env.record(rec.ID)
	old.SavesTransaction = false
	if err := env.table.ReplaceAll(context.Background(), asyncProject, []domain.MigrationRecord{old}); err != nil {
		t.Fatal(err)
	}
	if got := env.reap(t, rec.ID); got.ErrorMessage != wantPartial {
		t.Fatalf("record = %+v", got)
	}
}

type transactionNotSaved struct{ MigrationHistoryStore }

func (transactionNotSaved) SaveTransaction(context.Context, string, string, string, string) (bool, error) {
	return false, errors.New("platform database down")
}

func TestMigrationRun_WithoutASavedTransactionThereIsNoCommit(t *testing.T) {
	env := newAsyncEnv(t)
	env.history.table = transactionNotSaved{env.table}
	session := newFakeSession()
	session.saves = &lostRef
	env.svc.open = func(context.Context, *domain.DatabaseInstance) (migrationSession, error) { return session, nil }

	rec, err := env.apply("V1", "SELECT 1", false)

	if err != nil || rec.Status != migrationStatusFailed || rec.ErrorMessage != errCommitNotRecorded.Error() {
		t.Fatalf("rec = %+v, err = %v", rec, err)
	}
	if err := <-session.saveAnswered; !errors.Is(err, errCommitNotRecorded) {
		t.Errorf("the save answered %v", err)
	}
}

// A record the reaper has settled already must not be committed behind its back.
func TestMigrationRun_ASettledRecordRefusesTheCommit(t *testing.T) {
	env, session, rec := committingEnv(t)
	if err := <-session.saveAnswered; err != nil {
		t.Fatal(err)
	}
	env.svc.runsMu.Lock()
	run := env.svc.runs[rec.ID]
	env.svc.runsMu.Unlock()
	settled := env.record(rec.ID)
	settled.Status = migrationStatusFailed
	if _, err := env.table.Settle(context.Background(), settled); err != nil {
		t.Fatal(err)
	}

	if err := run.saveBeforeCommit(context.Background(), lostRef); !errors.Is(err, errCommitNotRecorded) {
		t.Errorf("err = %v", err)
	}
	session.finish <- nil
}

func TestMigrationRun_ARunThatCommittedKeepsNoTransaction(t *testing.T) {
	env, session, rec := committingEnv(t)
	if err := <-session.saveAnswered; err != nil {
		t.Fatal(err)
	}
	if got := env.record(rec.ID); got.TransactionID != lostRef.ID || got.TransactionDatabase != lostRef.Database {
		t.Fatalf("while COMMIT runs the record = %+v", got)
	}
	session.finish <- nil
	awaitCondition(t, "the record to be settled", func() bool { return env.record(rec.ID).Status != migrationStatusRunning })

	if got := env.record(rec.ID); got.Status != migrationStatusApplied || got.TransactionID != "" {
		t.Errorf("record = %+v", got)
	}
}

// panicsAtCommit saves its transaction and then panics, as the driver did on the way out of a COMMIT.
type panicsAtCommit struct{ *fakeSession }

func (panicsAtCommit) Exec(ctx context.Context, _ domain.MigrationRequest, _ time.Duration, save saveTransaction) error {
	if err := save(ctx, lostRef); err != nil {
		return err
	}
	panic(panicText)
}

// A panic once COMMIT may have been sent claims no rollback.
func TestMigrationRun_APanicAfterTheTransactionWasSavedIsNotCalledRolledBack(t *testing.T) {
	env := newAsyncEnv(t)
	env.svc.open = func(context.Context, *domain.DatabaseInstance) (migrationSession, error) {
		return panicsAtCommit{newFakeSession()}, nil
	}
	rec, err := env.apply("V1", "SELECT 1", true)
	if err != nil {
		t.Fatal(err)
	}
	awaitCondition(t, "the record to be settled", func() bool { return env.record(rec.ID).Status != migrationStatusRunning })

	got := env.record(rec.ID)
	if !got.OutcomeUnknown || got.TransactionID != lostRef.ID || strings.Contains(got.ErrorMessage, "rolled back and nothing") {
		t.Errorf("record = %+v", got)
	}
}

// savesAfterRead saves a transaction right after the reaper's last read of the record.
type savesAfterRead struct {
	MigrationHistoryStore
	reads *int
}

func (s savesAfterRead) Get(ctx context.Context, projectID, id string) (*domain.MigrationRecord, error) {
	record, err := s.MigrationHistoryStore.Get(ctx, projectID, id)
	if *s.reads++; *s.reads == 2 && err == nil {
		_, err = s.MigrationHistoryStore.SaveTransaction(ctx, projectID, id, lostRef.ID, lostRef.Database)
	}
	return record, err
}

// EXC-1297: the reaper's write stands only for the record it read. An id saved since is kept, and asked about on
// the next pass.
func TestReaper_DoesNotOverwriteATransactionSavedSinceItRead(t *testing.T) {
	for name, held := range map[string]string{"none when read": "", "another when read": "741"} {
		t.Run(name, func(t *testing.T) { requireSavedTransactionKept(t, held) })
	}
}

// requireSavedTransactionKept reaps a record that held a transaction when read and holds another when written.
func requireSavedTransactionKept(t *testing.T, held string) {
	t.Helper()
	env, _, rec := reaperEnv(t, true, 2*time.Minute)
	if held != "" {
		if _, err := env.table.SaveTransaction(context.Background(), asyncProject, rec.ID, held, "d"); err != nil {
			t.Fatal(err)
		}
	}
	says := &databaseSays{}
	says.outcome.Store(int32(schema.TransactionAborted))
	env.svc.ask = says.ask
	reads := 0
	env.history.table = savesAfterRead{MigrationHistoryStore: env.table, reads: &reads}

	n, err := env.svc.ReapOnce(context.Background())

	if err != nil || n != 0 {
		t.Fatalf("reaped %d err=%v", n, err)
	}
	if got := env.record(rec.ID); got.Status != migrationStatusRunning || got.TransactionID != lostRef.ID {
		t.Fatalf("record = %+v", got)
	}
	env.reap(t, rec.ID)
	if asked := says.asked.Load(); asked != lostRef {
		t.Errorf("asked about %v", asked)
	}
}
