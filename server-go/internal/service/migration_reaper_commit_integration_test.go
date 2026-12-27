//go:build integration

package service

import (
	"context"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/testutil/heldcommit"
)

// waitForSessions waits until a session of the run waits on the event.
func (e *runnerEnv) waitForSessions(t *testing.T, id, event string) {
	t.Helper()
	deadline := time.Now().Add(time.Minute)
	for time.Now().Before(deadline) {
		var n int
		// pg_stat_activity shows the wait events of the role's own sessions.
		if err := e.app.QueryRow("SELECT count(*) FROM pg_stat_activity WHERE application_name = $1 AND wait_event = $2",
			migrationTag(id), event).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n > 0 {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("no session of %s reached %s", id, event)
}

func (e *runnerEnv) reapLater(t *testing.T, id string) domain.MigrationRecord {
	t.Helper()
	reaper := e.pod("pod-b")
	reaper.now = (&migClock{now: time.Now().Add(5 * time.Minute)}).Now
	if n, err := reaper.ReapOnce(context.Background()); err != nil || n != 1 {
		t.Fatalf("reaped %d err=%v", n, err)
	}
	return e.record(t, id)
}

// EXC-1297: a pod dies during COMMIT and the database keeps the change. COMMIT is held after the commit is written,
// by a standby that never answers.
func TestReaperOnARealDatabase_APodThatDiedDuringACommitThatWasKeptSaysApplied(t *testing.T) {
	env := newRunnerEnv(t)
	env.pg.psql(t, "ALTER SYSTEM SET synchronous_standby_names = 'nobody'")
	env.pg.psql(t, "SELECT pg_reload_conf()")
	heldcommit.Await(t, env.pg.connect(t, "postgres", "p"))
	_, rec := env.crashPod(t, "V1", "CREATE TABLE kept (id int)")
	env.waitForSessions(t, rec.ID, "SyncRep")

	got := env.reapLater(t, rec.ID)

	if got.Status != migrationStatusApplied || got.ErrorMessage != "" || got.OutcomeUnknown {
		t.Errorf("record = %+v", got)
	}
	if !env.tableExists(t, "kept") {
		t.Error("the change was meant to be kept")
	}
}

// The same death while COMMIT still runs a deferred check: the database rolls the change back and says so.
func TestReaperOnARealDatabase_APodThatDiedDuringACommitThatWasLostSaysRolledBack(t *testing.T) {
	env := newRunnerEnv(t)
	_, rec := env.crashPod(t, "V1", `CREATE TABLE lost (id int);
		CREATE FUNCTION hold() RETURNS trigger LANGUAGE plpgsql AS 'BEGIN PERFORM pg_sleep(60); RETURN NULL; END';
		CREATE CONSTRAINT TRIGGER held AFTER INSERT ON lost DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION hold();
		INSERT INTO lost VALUES (1)`)
	env.waitForSessions(t, rec.ID, "PgSleep")

	got := env.reapLater(t, rec.ID)

	if got.Status != migrationStatusFailed || got.ErrorMessage != wantRolledBack || got.OutcomeUnknown {
		t.Errorf("record = %+v", got)
	}
	if env.tableExists(t, "lost") {
		t.Error("a lost commit left its table")
	}
}

// savedThenDead keeps the transaction and never returns, as a pod that died before it could send COMMIT.
type savedThenDead struct {
	MigrationHistoryStore
	saved chan struct{}
	gone  chan struct{}
}

func (s savedThenDead) SaveTransaction(ctx context.Context, projectID, id, transactionID, database string) (bool, error) {
	saved, err := s.MigrationHistoryStore.SaveTransaction(ctx, projectID, id, transactionID, database)
	close(s.saved)
	<-s.gone
	return saved, err
}

func TestReaperOnARealDatabase_APodThatDiedBetweenSavingAndCommitSaysRolledBack(t *testing.T) {
	env := newRunnerEnv(t)
	dying := savedThenDead{MigrationHistoryStore: env.table, saved: make(chan struct{}), gone: make(chan struct{})}
	defer close(dying.gone)
	pod := env.pod("pod-dead")
	pod.history = NewMigrationHistory(dying, env.root)
	rec, err := apply(pod, domain.MigrationRequest{Version: "V1", SQL: "CREATE TABLE unsent (id int)"})
	if err != nil {
		t.Fatal(err)
	}
	<-dying.saved
	pod.runsMu.Lock()
	run := pod.runs[rec.ID]
	pod.runsMu.Unlock()
	run.abandoned.Store(true)
	run.stopBeat()

	got := env.reapLater(t, rec.ID)

	if got.Status != migrationStatusFailed || got.ErrorMessage != wantRolledBack || got.OutcomeUnknown {
		t.Errorf("record = %+v", got)
	}
	if env.tableExists(t, "unsent") {
		t.Error("a change whose COMMIT was never sent is there")
	}
}
