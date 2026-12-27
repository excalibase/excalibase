//go:build integration

package service

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// runnerEnv is one tenant database and the platform history every pod of the control plane shares.
type runnerEnv struct {
	app     *sql.DB
	table   *MemoryMigrationHistoryStore
	history *MigrationHistory
	store   storage.InstanceStore
	vault   *fakeVault
	pg      *rolePostgres
	root    string
}

func newRunnerEnv(t *testing.T) *runnerEnv {
	t.Helper()
	pg := borrowRolePostgres(t)
	pg.psql(t, "CREATE ROLE excalibase_app LOGIN PASSWORD 'app-pass'; GRANT CREATE ON DATABASE app TO excalibase_app; "+
		"GRANT CREATE, USAGE ON SCHEMA public TO excalibase_app;")
	dir := t.TempDir()
	store, err := storage.NewFileSystemStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Create(&domain.DatabaseInstance{ProjectID: migGuardProject, Namespace: "ns", Status: "ACTIVE", DBType: domain.PostgreSQL}); err != nil {
		t.Fatal(err)
	}
	vault := newFakeVault()
	vault.Put("projects/"+migGuardProject+"/credentials/excalibase_app", map[string]string{
		"host": pg.host, "port": pg.port, "username": "excalibase_app", "password": "app-pass", "database": "app",
	})
	table := NewMemoryMigrationHistoryStore()
	return &runnerEnv{app: pg.connect(t, "excalibase_app", "app-pass"), table: table, history: NewMigrationHistory(table, dir), store: store, vault: vault, pg: pg, root: dir}
}

// pod is a control-plane replica of its own: its own runs and clock, the same platform history and tenant database.
func (e *runnerEnv) pod(name string) *MigrationService {
	svc := NewMigrationService(e.store, e.vault, e.history)
	svc.overrides = dsnOverrides{host: e.pg.host, port: e.pg.port, sslmode: "disable"}
	svc.replica = name
	svc.syncWait = 200 * time.Millisecond
	svc.queueWait = 300 * time.Millisecond
	return svc
}

func (e *runnerEnv) taggedSessions(t *testing.T, id string) int {
	t.Helper()
	var n int
	if err := e.app.QueryRow("SELECT count(*) FROM pg_stat_activity WHERE application_name = $1", migrationTag(id)).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func (e *runnerEnv) tableExists(t *testing.T, name string) bool {
	t.Helper()
	var found bool
	if err := e.app.QueryRow("SELECT to_regclass($1) IS NOT NULL", name).Scan(&found); err != nil {
		t.Fatal(err)
	}
	return found
}

func (e *runnerEnv) record(t *testing.T, id string) domain.MigrationRecord {
	t.Helper()
	got, err := e.table.Get(context.Background(), migGuardProject, id)
	if err != nil || got == nil {
		t.Fatalf("record %s: %v %v", id, got, err)
	}
	return *got
}

func (e *runnerEnv) waitStatus(t *testing.T, id, status string) domain.MigrationRecord {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		if rec := e.record(t, id); rec.Status == status {
			return rec
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("record %s never reached %s: %+v", id, status, e.record(t, id))
	return domain.MigrationRecord{}
}

func apply(svc *MigrationService, req domain.MigrationRequest) (*domain.MigrationRecord, error) {
	return svc.ApplyMigration(context.Background(), migGuardProject, req)
}

// A script that outlasts the wait answers RUNNING, holds the lock and its tagged sessions while it runs, and ends
// APPLIED with its time; a retry of its version in between gets the same run, and another version is busy.
func TestRunner_ASlowScriptAnswersRunningThenEndsApplied(t *testing.T) {
	env := newRunnerEnv(t)
	svc := env.pod("pod-a")
	script := "CREATE TABLE slow_done (id int); SELECT pg_sleep(3)"

	rec, err := apply(svc, domain.MigrationRequest{Version: "V1", Name: "slow", SQL: script})
	if err != nil || rec.Status != migrationStatusRunning || rec.ID == "" {
		t.Fatalf("rec=%+v err=%v, want RUNNING", rec, err)
	}
	if got := env.taggedSessions(t, rec.ID); got < 2 {
		t.Errorf("%d tagged sessions while running, want the lock's and the script's", got)
	}
	again, err := apply(svc, domain.MigrationRequest{Version: "V1", Name: "slow", SQL: script})
	if err != nil || again.ID != rec.ID {
		t.Fatalf("retry got %+v err=%v, want run %s", again, err, rec.ID)
	}
	if _, err := apply(svc, domain.MigrationRequest{Version: "V2", SQL: "CREATE TABLE other (id int)"}); !errors.Is(err, ErrMigrationBusy) {
		t.Fatalf("another version while the lock is held: err=%v, want busy", err)
	}

	done := env.waitStatus(t, rec.ID, migrationStatusApplied)
	if done.Output != "ok" || done.ExecutionTimeMs < 2500 || done.AppliedAt == nil {
		t.Errorf("final %+v", done)
	}
	if !env.tableExists(t, "slow_done") {
		t.Error("the migration did not run to its end")
	}
	deadline := time.Now().Add(10 * time.Second)
	for env.taggedSessions(t, rec.ID) > 0 && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	if env.taggedSessions(t, rec.ID) != 0 {
		t.Error("the run's sessions stayed open")
	}
	next, err := apply(svc, domain.MigrationRequest{Version: "V2", Name: "next", SQL: "CREATE TABLE other (id int)"})
	if err != nil {
		t.Fatal(err)
	}
	// RUNNING is an answer too: the request's wait can end before a slow database has finished.
	env.waitStatus(t, next.ID, migrationStatusApplied)
	if !env.tableExists(t, "other") {
		t.Error("the next version did not apply")
	}
}

func TestRunner_APastTheLimitRunEndsFailedWithThePlainSentence(t *testing.T) {
	env := newRunnerEnv(t)
	svc := env.pod("pod-a")
	svc.statementTimeout = time.Second
	svc.syncWait = 5 * time.Second
	rec, err := apply(svc, domain.MigrationRequest{Version: "V1", SQL: "CREATE TABLE cut_t (id int); SELECT pg_sleep(4)"})
	if err != nil || rec.Status != migrationStatusFailed {
		t.Fatalf("rec=%+v err=%v", rec, err)
	}
	want := "This statement ran longer than 1 second and was stopped. Split it into smaller steps or run it from your own SQL client."
	if rec.ErrorMessage != want {
		t.Errorf("message %q", rec.ErrorMessage)
	}
	if env.tableExists(t, "cut_t") {
		t.Error("a stopped versioned script left its first statement")
	}
}

// Each statement is under the limit but the migration as a whole is not: the whole run has its cap too.
func TestRunner_TheWholeRunHasTheLimitToo(t *testing.T) {
	env := newRunnerEnv(t)
	svc := env.pod("pod-a")
	svc.statementTimeout = 2 * time.Second
	svc.runGrace = 0
	svc.syncWait = 10 * time.Second
	rec, err := apply(svc, domain.MigrationRequest{SQL: "SELECT pg_sleep(1.5); SELECT pg_sleep(1.5); SELECT pg_sleep(1.5)"})
	if err != nil || rec.Status != migrationStatusFailed {
		t.Fatalf("rec=%+v err=%v", rec, err)
	}
	if !strings.Contains(rec.ErrorMessage, "This migration ran longer than 2 seconds and was stopped.") {
		t.Errorf("message %q", rec.ErrorMessage)
	}
}

// crashPod starts a migration on a pod and then makes the pod "die": its heartbeat stops and it never settles, while
// the statement it sent goes on in the database, as a killed process's backend does.
func (e *runnerEnv) crashPod(t *testing.T, version, script string) (*MigrationService, domain.MigrationRecord) {
	t.Helper()
	svc := e.pod("pod-dead")
	rec, err := apply(svc, domain.MigrationRequest{Version: version, Name: "doomed", SQL: script})
	if err != nil || rec.Status != migrationStatusRunning {
		t.Fatalf("rec=%+v err=%v", rec, err)
	}
	svc.runsMu.Lock()
	run := svc.runs[rec.ID]
	svc.runsMu.Unlock()
	run.abandoned.Store(true)
	run.stopBeat()
	return svc, *rec
}

// The reaper of another pod ends the dead pod's statement, so its DDL never commits, frees the lock, and says so.
func TestReaperOnARealDatabase_AfterAPodDiesTheStatementIsEndedAndTheRecordSaysRolledBack(t *testing.T) {
	env := newRunnerEnv(t)
	_, rec := env.crashPod(t, "V1", "CREATE TABLE doomed (id int); SELECT pg_sleep(60)")
	// The request answers after a set wait, however far the script has got: the statement running is what is needed.
	env.waitForSessions(t, rec.ID, "PgSleep")
	if env.taggedSessions(t, rec.ID) < 2 {
		t.Fatal("the dead pod's sessions are not there to be ended")
	}
	var bystander atomic.Bool
	other := env.pg.connect(t, "excalibase_app", "app-pass")
	go func() {
		_, err := other.Exec("SELECT set_config('application_name','excalibase-migration:someone-else',false), pg_sleep(30)")
		bystander.Store(err != nil)
	}()
	env.waitForSessions(t, "someone-else", "PgSleep")

	reaper := env.pod("pod-b")
	clock := &migClock{now: time.Now().Add(5 * time.Minute)}
	reaper.now = clock.Now
	n, err := reaper.ReapOnce(context.Background())
	if err != nil || n != 1 {
		t.Fatalf("reaped %d err=%v", n, err)
	}
	got := env.record(t, rec.ID)
	if got.Status != migrationStatusFailed || got.ErrorMessage != wantRolledBack {
		t.Fatalf("got %+v", got)
	}
	deadline := time.Now().Add(10 * time.Second)
	for env.taggedSessions(t, rec.ID) > 0 && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	if env.taggedSessions(t, rec.ID) != 0 {
		t.Error("the dead run's sessions are still in the database")
	}
	if env.tableExists(t, "doomed") {
		t.Error("a statement the reaper ended committed its DDL")
	}
	var others int
	_ = env.app.QueryRow("SELECT count(*) FROM pg_stat_activity WHERE application_name = 'excalibase-migration:someone-else'").Scan(&others)
	if others != 1 || bystander.Load() {
		t.Errorf("a session with another tag was touched: %d left, ended=%v", others, bystander.Load())
	}
	next, err := apply(reaper, domain.MigrationRequest{Version: "V1", Name: "again", SQL: "CREATE TABLE doomed (id int)"})
	if err != nil {
		t.Fatalf("the version and the lock are free again: %v", err)
	}
	// RUNNING is an answer too: the request's wait can end before a slow database has finished.
	env.waitStatus(t, next.ID, migrationStatusApplied)
	if !env.tableExists(t, "doomed") {
		t.Error("the version run again did not apply")
	}
}

func TestReaperOnARealDatabase_AnUnversionedRunSaysItMayBePartlyApplied(t *testing.T) {
	env := newRunnerEnv(t)
	_, rec := env.crashPod(t, "", "CREATE TABLE doomed_u (id int); SELECT pg_sleep(60)")
	reaper := env.pod("pod-b")
	reaper.now = (&migClock{now: time.Now().Add(5 * time.Minute)}).Now
	if n, err := reaper.ReapOnce(context.Background()); err != nil || n != 1 {
		t.Fatalf("reaped %d err=%v", n, err)
	}
	if got := env.record(t, rec.ID); got.ErrorMessage != wantPartial {
		t.Fatalf("got %+v", got)
	}
}

// Another pod's reaper leaves a run whose owner is beating alone, and the lock keeps the second pod out.
func TestReaperOnARealDatabase_APodThatStillBeatsIsNotTouchedAndTwoPodsAreSerialised(t *testing.T) {
	env := newRunnerEnv(t)
	podA := env.pod("pod-a")
	rec, err := apply(podA, domain.MigrationRequest{Version: "V1", SQL: "CREATE TABLE alive (id int); SELECT pg_sleep(4)"})
	if err != nil || rec.Status != migrationStatusRunning {
		t.Fatalf("rec=%+v err=%v", rec, err)
	}
	podB := env.pod("pod-b")
	if n, err := podB.ReapOnce(context.Background()); err != nil || n != 0 {
		t.Fatalf("pod B reaped %d (err %v) a run that is beating", n, err)
	}
	if _, err := apply(podB, domain.MigrationRequest{Version: "V2", SQL: "CREATE TABLE b_t (id int)"}); !errors.Is(err, ErrMigrationBusy) {
		t.Fatalf("pod B during pod A's run: err=%v, want busy", err)
	}
	if got, err := apply(podB, domain.MigrationRequest{Version: "V1", SQL: "CREATE TABLE alive (id int); SELECT pg_sleep(4)"}); err != nil || got.ID != rec.ID {
		t.Fatalf("pod B retrying V1: %+v err=%v, want pod A's run", got, err)
	}
	env.waitStatus(t, rec.ID, migrationStatusApplied)
	if !env.tableExists(t, "alive") {
		t.Error("pod A's migration did not apply")
	}
}

// Cut off from the platform database, a pod stops its own statement: the database rolls it back before another pod
// would call it dead.
func TestRunner_TwoFailedHeartbeatsEndTheStatementAndLeaveNoPartialDDL(t *testing.T) {
	env := newRunnerEnv(t)
	svc := env.pod("pod-a")
	svc.history = NewMigrationHistory(&heartbeatFails{MigrationHistoryStore: env.table}, env.root)
	svc.heartbeatEvery = 50 * time.Millisecond
	svc.syncWait = time.Millisecond
	rec, err := apply(svc, domain.MigrationRequest{Version: "V1", SQL: "CREATE TABLE cut_off (id int); SELECT pg_sleep(60)"})
	if err != nil || rec.Status != migrationStatusRunning {
		t.Fatalf("rec=%+v err=%v", rec, err)
	}
	got := env.waitStatus(t, rec.ID, migrationStatusFailed)
	if !strings.Contains(got.ErrorMessage, "lost contact") || !strings.Contains(got.ErrorMessage, "rolled back") {
		t.Errorf("message %q", got.ErrorMessage)
	}
	deadline := time.Now().Add(10 * time.Second)
	for env.taggedSessions(t, rec.ID) > 0 && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	if env.taggedSessions(t, rec.ID) != 0 || env.tableExists(t, "cut_off") {
		t.Errorf("the statement kept going or committed: sessions=%d", env.taggedSessions(t, rec.ID))
	}
}
