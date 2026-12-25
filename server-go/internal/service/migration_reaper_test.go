package service

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

const (
	wantRolledBack = "The migration was interrupted when the service restarted. It was rolled back and nothing was applied. Run it again."
	wantPartial    = "The migration was interrupted when the service restarted. It may have been partly applied; check your schema before running it again."
)

// fakeTerminate records which tags the reaper asked the database to end and answers what the test set.
type fakeTerminate struct {
	mu      sync.Mutex
	tags    []string
	answer  []reapedBackend
	failure error
}

func (f *fakeTerminate) run(_ context.Context, _ *domain.DatabaseInstance, tag string) ([]reapedBackend, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.tags = append(f.tags, tag)
	return f.answer, f.failure
}

func (f *fakeTerminate) asked() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.tags...)
}

// reaperEnv holds one RUNNING record whose owner (another replica) stopped beating a while ago.
func reaperEnv(t *testing.T, atomic bool, age time.Duration) (*asyncEnv, *fakeTerminate, domain.MigrationRecord) {
	t.Helper()
	env := newAsyncEnv(t)
	terminate := &fakeTerminate{answer: []reapedBackend{{State: "active"}, {State: "idle"}}}
	env.svc.terminate = terminate.run
	env.svc.leaseTTL = 90 * time.Second
	beat := env.clock.Now().Add(-age)
	rec := domain.MigrationRecord{
		ID: "mig-1", ProjectID: asyncProject, Version: "V1", SQL: "SELECT 1", Status: migrationStatusRunning,
		Replica: "pod-dead", Atomic: atomic, SavesTransaction: atomic, StartedAt: &domain.UTCTime{Time: beat}, HeartbeatAt: &domain.UTCTime{Time: beat},
	}
	if _, err := env.table.Insert(context.Background(), rec); err != nil {
		t.Fatal(err)
	}
	return env, terminate, rec
}

func TestReaper_AVersionedRunWhoseOwnerStoppedIsEndedAndSaysRolledBack(t *testing.T) {
	env, terminate, rec := reaperEnv(t, true, 2*time.Minute)
	n, err := env.svc.ReapOnce(context.Background())
	if err != nil || n != 1 {
		t.Fatalf("reaped %d err=%v", n, err)
	}
	got := env.record(rec.ID)
	if got.Status != migrationStatusFailed || got.ErrorMessage != wantRolledBack || got.Output != wantRolledBack {
		t.Fatalf("got %+v", got)
	}
	if tags := terminate.asked(); len(tags) != 1 || tags[0] != migrationTag(rec.ID) {
		t.Fatalf("asked to end %v, want only the tag of this run", tags)
	}
}

func TestReaper_AnUnversionedRunSaysItMayBePartlyApplied(t *testing.T) {
	env, _, rec := reaperEnv(t, false, 2*time.Minute)
	if _, err := env.svc.ReapOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := env.record(rec.ID); got.Status != migrationStatusFailed || got.ErrorMessage != wantPartial {
		t.Fatalf("got %+v", got)
	}
}

// Nothing was running in the database: the script may have finished, so nothing may be claimed rolled back.
func TestReaper_AVersionedRunWithNoStatementToEndDoesNotClaimARollback(t *testing.T) {
	for name, answer := range map[string][]reapedBackend{"no backend": nil, "only the idle lock session": {{State: "idle"}}} {
		env, terminate, rec := reaperEnv(t, true, 2*time.Minute)
		terminate.answer = answer
		if _, err := env.svc.ReapOnce(context.Background()); err != nil {
			t.Fatal(err)
		}
		if got := env.record(rec.ID); got.ErrorMessage != wantPartial {
			t.Fatalf("%s: got %q", name, got.ErrorMessage)
		}
	}
}

func TestReaper_ARunInsideItsLeaseIsLeftAlone(t *testing.T) {
	env, terminate, rec := reaperEnv(t, true, 30*time.Second)
	n, err := env.svc.ReapOnce(context.Background())
	if err != nil || n != 0 {
		t.Fatalf("reaped %d err=%v", n, err)
	}
	if got := env.record(rec.ID); got.Status != migrationStatusRunning {
		t.Fatalf("a fresh run was settled: %+v", got)
	}
	if len(terminate.asked()) != 0 {
		t.Fatal("the database was asked to end a fresh run")
	}
}

func TestReaper_ADatabaseThatCannotBeReachedKeepsTheRecordRunning(t *testing.T) {
	env, terminate, rec := reaperEnv(t, true, 2*time.Minute)
	terminate.failure = errors.New("connection refused")
	n, _ := env.svc.ReapOnce(context.Background())
	if n != 0 {
		t.Fatalf("reaped %d with the database down", n)
	}
	if got := env.record(rec.ID); got.Status != migrationStatusRunning {
		t.Fatalf("the outcome was guessed: %+v", got)
	}
	terminate.failure = nil
	if n, _ := env.svc.ReapOnce(context.Background()); n != 1 {
		t.Fatalf("the next tick reaped %d, want 1", n)
	}
}

func TestReaper_NeverEndsARunOfItsOwnReplica(t *testing.T) {
	env, terminate, _ := reaperEnv(t, true, 2*time.Minute)
	rec, _ := env.apply("V9", "SELECT pg_sleep(100)", true)
	session := env.session(t)
	env.clock.Advance(5 * time.Minute)
	if _, err := env.svc.ReapOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := env.record(rec.ID); got.Status != migrationStatusRunning {
		t.Fatalf("the reaper ended a run its own replica still holds: %+v", got)
	}
	for _, tag := range terminate.asked() {
		if strings.Contains(tag, rec.ID) {
			t.Fatalf("asked to end %s", tag)
		}
	}
	session.finish <- nil
}

func TestReaper_ARunThatSettledMeanwhileIsNotOverwritten(t *testing.T) {
	env, _, rec := reaperEnv(t, true, 2*time.Minute)
	done := rec
	done.Status = migrationStatusApplied
	env.svc.terminate = func(ctx context.Context, _ *domain.DatabaseInstance, _ string) ([]reapedBackend, error) {
		_, _ = env.table.Settle(ctx, done)
		return []reapedBackend{{State: "active"}}, nil
	}
	if _, err := env.svc.ReapOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := env.record(rec.ID); got.Status != migrationStatusApplied {
		t.Fatalf("got %+v, the reaper overwrote the owner's result", got)
	}
}

type migrationLeader struct{ on bool }

func (f migrationLeader) IsLeader(context.Context) (bool, error) { return f.on, nil }

func TestStartReaper_OnlyTheLeaderReaps(t *testing.T) {
	for _, leading := range []bool{false, true} {
		env, _, rec := reaperEnv(t, true, 2*time.Minute)
		stop := env.svc.StartReaper(context.Background(), migrationLeader{on: leading}, 5*time.Millisecond)
		time.Sleep(60 * time.Millisecond)
		stop()
		settled := env.record(rec.ID).Status == migrationStatusFailed
		if settled != leading {
			t.Fatalf("leading=%v: settled=%v", leading, settled)
		}
	}
}

// unreadableInstances cannot read the project row.
type unreadableInstances struct{ storage.InstanceStore }

func (unreadableInstances) FindByProjectID(string) (*domain.DatabaseInstance, error) {
	return nil, errors.New("platform database down")
}

// A project row that cannot be read is not a project that is gone: nothing may be settled on a guess.
func TestReaper_AProjectThatCannotBeReadKeepsTheRecordRunning(t *testing.T) {
	env, terminate, rec := reaperEnv(t, true, 2*time.Minute)
	env.svc.store = unreadableInstances{InstanceStore: env.svc.store}
	if n, _ := env.svc.ReapOnce(context.Background()); n != 0 {
		t.Fatalf("settled %d with the project unreadable", n)
	}
	if got := env.record(rec.ID); got.Status != migrationStatusRunning || len(terminate.asked()) != 0 {
		t.Fatalf("got %+v", got)
	}
}

// A project that is gone has nothing to end: its dead run is settled.
func TestReaper_ADeletedProjectsRunIsSettled(t *testing.T) {
	env, terminate, rec := reaperEnv(t, true, 2*time.Minute)
	_ = env.svc.store.Delete(asyncProject)
	if n, _ := env.svc.ReapOnce(context.Background()); n != 1 {
		t.Fatalf("settled %d, want 1", n)
	}
	if got := env.record(rec.ID); got.Status != migrationStatusFailed || len(terminate.asked()) != 0 {
		t.Fatalf("got %+v", got)
	}
}

// staleList answers the list of RUNNING records from a moment ago, as one read before the owner's heartbeat does.
type staleList struct {
	MigrationHistoryStore
	old []domain.MigrationRecord
}

func (s staleList) ListRunning(context.Context) ([]domain.MigrationRecord, error) { return s.old, nil }

// The list may be a moment old: a heartbeat that landed since saves the run, and nothing is ended.
func TestReaper_AHeartbeatThatLandedSinceTheListSavesTheRun(t *testing.T) {
	env, terminate, rec := reaperEnv(t, true, 2*time.Minute)
	stale, _ := env.table.ListRunning(context.Background())
	if ok, err := env.table.Heartbeat(context.Background(), asyncProject, rec.ID, env.clock.Now()); err != nil || !ok {
		t.Fatalf("ok=%v err=%v", ok, err)
	}
	env.history.table = staleList{MigrationHistoryStore: env.table, old: stale}
	if n, err := env.svc.ReapOnce(context.Background()); err != nil || n != 0 {
		t.Fatalf("reaped %d err=%v", n, err)
	}
	if got := env.record(rec.ID); got.Status != migrationStatusRunning || len(terminate.asked()) != 0 {
		t.Fatalf("a run that beat in time was ended: %+v, asked %v", got, terminate.asked())
	}
}
