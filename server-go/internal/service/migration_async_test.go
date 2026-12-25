package service

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/schema"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

const asyncProject = "async"

// fakeSession stands in for the tenant database: Exec blocks until the test lets it end or its context is cancelled.
type fakeSession struct {
	// saves is the transaction Exec hands over before it "commits"; what the save answered goes to saveAnswered.
	saves        *schema.TransactionRef
	saveAnswered chan error
	started      chan struct{}
	finish       chan error
	closed       atomic.Int32
	tagged       atomic.Value
	once         sync.Once
	tagErr       error
	// stopped, when set, is what Exec returns once its context ends.
	stopped error
}

func newFakeSession() *fakeSession {
	return &fakeSession{started: make(chan struct{}), finish: make(chan error, 1), saveAnswered: make(chan error, 1)}
}

func (f *fakeSession) Tag(_ context.Context, tag string) error {
	f.tagged.Store(tag)
	return f.tagErr
}

func (f *fakeSession) Exec(ctx context.Context, _ domain.MigrationRequest, _ time.Duration, save saveTransaction) error {
	if f.saves != nil {
		err := save(ctx, *f.saves)
		f.saveAnswered <- err
		if err != nil {
			return err
		}
	}
	f.once.Do(func() { close(f.started) })
	select {
	case err := <-f.finish:
		return err
	case <-ctx.Done():
		if f.stopped != nil {
			return f.stopped
		}
		return ctx.Err()
	}
}

func (f *fakeSession) Close() { f.closed.Add(1) }

type asyncEnv struct {
	svc      *MigrationService
	history  *MigrationHistory
	table    *MemoryMigrationHistoryStore
	sessions chan *fakeSession
	opened   atomic.Int32
	clock    *migClock
}

type migClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *migClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *migClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

func newAsyncEnv(t *testing.T) *asyncEnv {
	t.Helper()
	dir := t.TempDir()
	instances, err := storage.NewFileSystemStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := instances.Create(&domain.DatabaseInstance{ProjectID: asyncProject, Namespace: "ns", Status: "ACTIVE", DBType: domain.PostgreSQL}); err != nil {
		t.Fatal(err)
	}
	table := NewMemoryMigrationHistoryStore()
	history := NewMigrationHistory(table, dir)
	env := &asyncEnv{history: history, table: table, sessions: make(chan *fakeSession, 8),
		clock: &migClock{now: time.Date(2026, 12, 23, 1, 0, 0, 0, time.UTC)}}
	svc := NewMigrationService(instances, newFakeVault(), history)
	svc.now = env.clock.Now
	svc.syncWait = 60 * time.Millisecond
	svc.heartbeatEvery = time.Hour
	svc.recordBackoff = time.Millisecond
	svc.replica = "pod-a"
	svc.open = func(context.Context, *domain.DatabaseInstance) (migrationSession, error) {
		env.opened.Add(1)
		session := newFakeSession()
		env.sessions <- session
		return session, nil
	}
	env.svc = svc
	return env
}

func (e *asyncEnv) apply(version, script string, async bool) (*domain.MigrationRecord, error) {
	return e.svc.ApplyMigration(context.Background(), asyncProject, domain.MigrationRequest{Version: version, Name: "n", SQL: script, Async: async})
}

func (e *asyncEnv) session(t *testing.T) *fakeSession {
	t.Helper()
	select {
	case s := <-e.sessions:
		return s
	case <-time.After(3 * time.Second):
		t.Fatal("no database session was opened")
		return nil
	}
}

func awaitCondition(t *testing.T, what string, check func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if check() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func (e *asyncEnv) record(id string) domain.MigrationRecord {
	got, _ := e.table.Get(context.Background(), asyncProject, id)
	if got == nil {
		return domain.MigrationRecord{}
	}
	return *got
}

// A fast script answers with its final record, as it did before the run moved to the background.
func TestApplyMigration_AFastScriptAnswersTheFinalRecord(t *testing.T) {
	env := newAsyncEnv(t)
	env.svc.syncWait = 5 * time.Second
	go func() { env.session(t).finish <- nil }()

	rec, err := env.apply("V1", "CREATE TABLE a (id int)", false)
	if err != nil {
		t.Fatal(err)
	}
	if rec.Status != migrationStatusApplied || rec.Output != "ok" || rec.AppliedAt == nil || rec.ID == "" {
		t.Fatalf("got %+v, want the final APPLIED record", rec)
	}
	stored := env.record(rec.ID)
	if stored.Status != migrationStatusApplied || stored.Checksum != migrationChecksum("CREATE TABLE a (id int)") {
		t.Fatalf("stored %+v", stored)
	}
}

func TestApplyMigration_AScriptPastTheWaitAnswersRunningAndFinishesInTheBackground(t *testing.T) {
	env := newAsyncEnv(t)
	slow := make(chan *fakeSession, 1)
	go func() { slow <- env.session(t) }()

	rec, err := env.apply("V1", "SELECT pg_sleep(100)", false)
	if err != nil {
		t.Fatal(err)
	}
	if rec.Status != migrationStatusRunning || rec.ID == "" || rec.StartedAt == nil {
		t.Fatalf("got %+v, want RUNNING with an id", rec)
	}
	session := <-slow
	if session.closed.Load() != 0 {
		t.Fatal("the lock was released while the migration still runs")
	}
	if got := env.record(rec.ID); got.Status != migrationStatusRunning {
		t.Fatalf("stored status %q while running", got.Status)
	}
	fetched, err := env.svc.GetMigration(context.Background(), asyncProject, rec.ID)
	if err != nil || fetched.Status != migrationStatusRunning {
		t.Fatalf("status poll: %+v err=%v", fetched, err)
	}

	env.clock.Advance(3 * time.Second)
	session.finish <- nil
	awaitCondition(t, "the run to settle", func() bool { return env.record(rec.ID).Status == migrationStatusApplied })
	final := env.record(rec.ID)
	if final.Output != "ok" || final.AppliedAt == nil || final.ExecutionTimeMs <= 0 {
		t.Fatalf("final record %+v", final)
	}
	awaitCondition(t, "the lock to be released", func() bool { return session.closed.Load() == 1 })
}

func TestApplyMigration_PreferAsyncAnswersRunningAtOnce(t *testing.T) {
	env := newAsyncEnv(t)
	env.svc.syncWait = time.Hour
	started := time.Now()
	rec, err := env.apply("", "SELECT 1", true)
	if err != nil || rec.Status != migrationStatusRunning {
		t.Fatalf("rec=%+v err=%v", rec, err)
	}
	if time.Since(started) > 2*time.Second {
		t.Fatal("an async request waited for the run")
	}
	env.session(t).finish <- nil
}

func TestApplyMigration_AFailedBackgroundRunIsFailedWithItsMessage(t *testing.T) {
	env := newAsyncEnv(t)
	slow := make(chan *fakeSession, 1)
	go func() { slow <- env.session(t) }()
	rec, _ := env.apply("V1", "SELECT 1/0", false)
	(<-slow).finish <- errors.New("division by zero")
	awaitCondition(t, "the run to fail", func() bool { return env.record(rec.ID).Status == migrationStatusFailed })
	if got := env.record(rec.ID); !strings.Contains(got.ErrorMessage, "division by zero") {
		t.Fatalf("got %+v", got)
	}
}

// A client that lost its 202 and asks again gets the run it started, not a second run.
func TestApplyMigration_ASameVersionRetryAttachesToTheRunningRecord(t *testing.T) {
	env := newAsyncEnv(t)
	first, err := env.apply("V1", "SELECT pg_sleep(100)", true)
	if err != nil {
		t.Fatal(err)
	}
	session := env.session(t)

	again, err := env.apply("V1", "SELECT pg_sleep(100)", true)
	if err != nil || again.ID != first.ID || again.Status != migrationStatusRunning {
		t.Fatalf("retry got %+v err=%v, want the record of the first run", again, err)
	}
	if env.opened.Load() != 1 {
		t.Fatalf("%d sessions opened, want 1: the retry must not touch the database", env.opened.Load())
	}
	if _, err := env.apply("V1", "SELECT pg_sleep(200)", true); !errors.Is(err, ErrMigrationDrift) {
		t.Fatalf("other SQL for a running version: err=%v, want drift", err)
	}
	session.finish <- nil
}

func TestApplyMigration_ASecondRunOnAnotherVersionIsBusyWhileTheLockIsHeld(t *testing.T) {
	env := newAsyncEnv(t)
	first, _ := env.apply("V1", "SELECT pg_sleep(100)", true)
	session := env.session(t)
	env.svc.open = func(context.Context, *domain.DatabaseInstance) (migrationSession, error) {
		return nil, ErrMigrationBusy
	}
	if _, err := env.apply("V2", "SELECT 1", true); !errors.Is(err, ErrMigrationBusy) {
		t.Fatalf("err=%v, want busy", err)
	}
	session.finish <- nil
	awaitCondition(t, "V1 to settle", func() bool { return env.record(first.ID).Status == migrationStatusApplied })
}

func TestApplyMigration_AtTheRunCapTheNextIsRefused(t *testing.T) {
	env := newAsyncEnv(t)
	env.svc.maxRuns = 1
	if _, err := env.apply("V1", "SELECT 1", true); err != nil {
		t.Fatal(err)
	}
	session := env.session(t)
	if _, err := env.apply("V2", "SELECT 2", true); !errors.Is(err, ErrMigrationTooManyRuns) {
		t.Fatalf("err=%v, want the cap error", err)
	}
	session.finish <- nil
	awaitCondition(t, "the slot to be free", func() bool { return env.svc.runningCount() == 0 })
	if _, err := env.apply("V3", "SELECT 3", true); err != nil {
		t.Fatalf("after the first ended: %v", err)
	}
	env.session(t).finish <- nil
}

func TestApplyMigration_AnUnversionedRetryWithTheSameKeyAttaches(t *testing.T) {
	env := newAsyncEnv(t)
	req := domain.MigrationRequest{Name: "n", SQL: "SELECT 1", Async: true, IdempotencyKey: "key-1"}
	first, err := env.svc.ApplyMigration(context.Background(), asyncProject, req)
	if err != nil {
		t.Fatal(err)
	}
	session := env.session(t)
	again, err := env.svc.ApplyMigration(context.Background(), asyncProject, req)
	if err != nil || again.ID != first.ID {
		t.Fatalf("again=%+v err=%v, want the first run", again, err)
	}
	other := req
	other.IdempotencyKey = "key-2"
	env.svc.open = func(context.Context, *domain.DatabaseInstance) (migrationSession, error) {
		return nil, ErrMigrationBusy
	}
	if _, err := env.svc.ApplyMigration(context.Background(), asyncProject, other); !errors.Is(err, ErrMigrationBusy) {
		t.Fatalf("another key: err=%v, want busy", err)
	}
	session.finish <- nil
}

func TestMigrationRun_TagsItsSessionWithTheRecordID(t *testing.T) {
	env := newAsyncEnv(t)
	rec, _ := env.apply("V1", "SELECT 1", true)
	session := env.session(t)
	awaitCondition(t, "the session to be tagged", func() bool { return session.tagged.Load() != nil })
	if got := session.tagged.Load().(string); got != migrationTag(rec.ID) || !strings.Contains(got, rec.ID) {
		t.Fatalf("tag %q", got)
	}
	session.finish <- nil
}

func TestMigrationRun_ASessionThatCannotBeTaggedFailsTheRunWithoutRunningIt(t *testing.T) {
	env := newAsyncEnv(t)
	env.svc.open = func(context.Context, *domain.DatabaseInstance) (migrationSession, error) {
		session := newFakeSession()
		session.tagErr = errors.New("cannot name the session")
		env.sessions <- session
		return session, nil
	}
	rec, _ := env.apply("V1", "SELECT 1", true)
	awaitCondition(t, "the run to fail", func() bool { return env.record(rec.ID).Status == migrationStatusFailed })
	select {
	case <-env.session(t).started:
		t.Fatal("a script ran on a session the reaper could not find")
	default:
	}
}

func TestMigrationRun_TheHeartbeatMovesWhileItRuns(t *testing.T) {
	env := newAsyncEnv(t)
	env.svc.heartbeatEvery = 10 * time.Millisecond
	rec, _ := env.apply("V1", "SELECT pg_sleep(100)", true)
	session := env.session(t)
	first := *env.record(rec.ID).HeartbeatAt
	env.clock.Advance(45 * time.Second)
	awaitCondition(t, "the heartbeat to move", func() bool { return env.record(rec.ID).HeartbeatAt.Time.After(first.Time) })
	session.finish <- nil
}

// heartbeatFails refuses the heartbeat writes and lets the rest through.
type heartbeatFails struct {
	MigrationHistoryStore
	calls atomic.Int32
}

func (h *heartbeatFails) Heartbeat(context.Context, string, string, time.Time) (bool, error) {
	h.calls.Add(1)
	return false, errors.New("platform database unreachable")
}

// A pod cut off from the platform database must stop its statement before the reaper declares it dead elsewhere.
func TestMigrationRun_TwoFailedHeartbeatsStopTheStatement(t *testing.T) {
	env := newAsyncEnv(t)
	failing := &heartbeatFails{MigrationHistoryStore: env.table}
	env.history.table = failing
	env.svc.heartbeatEvery = 5 * time.Millisecond
	rec, _ := env.apply("V1", "SELECT pg_sleep(100)", true)
	session := env.session(t)
	awaitCondition(t, "the run to stop", func() bool { return env.record(rec.ID).Status == migrationStatusFailed })
	if failing.calls.Load() < 2 {
		t.Fatalf("%d heartbeat tries, want at least 2", failing.calls.Load())
	}
	if msg := env.record(rec.ID).ErrorMessage; !strings.Contains(msg, "lost contact") {
		t.Fatalf("message %q", msg)
	}
	awaitCondition(t, "the lock to be released", func() bool { return session.closed.Load() == 1 })
}

// notRunning says the record is no longer RUNNING, as when the reaper settled it.
type notRunning struct{ MigrationHistoryStore }

func (notRunning) Heartbeat(context.Context, string, string, time.Time) (bool, error) {
	return false, nil
}

func TestMigrationRun_ARecordSettledElsewhereStopsTheStatement(t *testing.T) {
	env := newAsyncEnv(t)
	env.history.table = notRunning{env.table}
	env.svc.heartbeatEvery = 5 * time.Millisecond
	_, _ = env.apply("V1", "SELECT pg_sleep(100)", true)
	session := env.session(t)
	awaitCondition(t, "the statement to be stopped", func() bool { return session.closed.Load() == 1 })
}

func TestWaitForRuns_WaitsForAShortRunAndLeavesALongOneRunning(t *testing.T) {
	env := newAsyncEnv(t)
	rec, _ := env.apply("V1", "SELECT 1", true)
	session := env.session(t)

	short, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	if env.svc.WaitForRuns(short) {
		t.Fatal("reported done while a run was still going")
	}
	if got := env.record(rec.ID); got.Status != migrationStatusRunning {
		t.Fatalf("an abandoned run was settled: %+v", got)
	}
	session.finish <- nil
	if !env.svc.WaitForRuns(context.Background()) {
		t.Fatal("did not report done after the run ended")
	}
	if env.record(rec.ID).Status != migrationStatusApplied {
		t.Fatalf("got %+v", env.record(rec.ID))
	}
}

func TestApplyMigration_AClientThatLeavesDoesNotCancelTheRun(t *testing.T) {
	env := newAsyncEnv(t)
	env.svc.syncWait = time.Hour
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan *domain.MigrationRecord, 1)
	go func() {
		rec, _ := env.svc.ApplyMigration(ctx, asyncProject, domain.MigrationRequest{Version: "V1", SQL: "SELECT pg_sleep(100)"})
		done <- rec
	}()
	session := env.session(t)
	cancel()
	rec := <-done
	if rec == nil || rec.Status != migrationStatusRunning {
		t.Fatalf("got %+v, want the RUNNING record", rec)
	}
	select {
	case <-session.finish:
	case <-time.After(50 * time.Millisecond):
	}
	if env.record(rec.ID).Status != migrationStatusRunning {
		t.Fatal("the run ended with its request")
	}
	session.finish <- nil
}

// Two retries of one version at the same moment: the one that loses the lock finds the winner's run, not a busy answer.
func TestApplyMigration_ALoserOfTheLockRaceAttachesToTheWinnersRun(t *testing.T) {
	env := newAsyncEnv(t)
	winner := make(chan domain.MigrationRecord, 1)
	env.svc.open = func(ctx context.Context, _ *domain.DatabaseInstance) (migrationSession, error) {
		// The other request took the lock and saved its record between this request's first look and its lock.
		rec := domain.MigrationRecord{ProjectID: asyncProject, Version: "V1", SQL: "SELECT 1", Status: migrationStatusRunning,
			Checksum: migrationChecksum("SELECT 1"), HeartbeatAt: &domain.UTCTime{Time: env.clock.Now()}}
		if err := env.history.Record(ctx, env.clock.Now(), &rec); err != nil {
			t.Error(err)
		}
		winner <- rec
		return nil, ErrMigrationBusy
	}
	got, err := env.apply("V1", "SELECT 1", true)
	if err != nil || got.ID != (<-winner).ID {
		t.Fatalf("got %+v err=%v, want the winner's run", got, err)
	}
}

// An id of another project answers as one that never existed: the same ErrMigrationNotFound.
func TestGetMigration_AnotherProjectsRecordIsNotFound(t *testing.T) {
	env := newAsyncEnv(t)
	other := domain.MigrationRecord{ID: "mig-x", ProjectID: "someone-else", SQL: "select 1", Status: migrationStatusApplied}
	if _, err := env.table.Insert(context.Background(), other); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"mig-x", "never-existed"} {
		if _, err := env.svc.GetMigration(context.Background(), asyncProject, id); !errors.Is(err, ErrMigrationNotFound) {
			t.Fatalf("%s: err=%v, want not found", id, err)
		}
	}
	if got, err := env.svc.GetMigration(context.Background(), "someone-else", "mig-x"); err != nil || got.ID != "mig-x" {
		t.Fatalf("the owner reads its own record: %+v err=%v", got, err)
	}
}
