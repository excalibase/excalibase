package service

import (
	"context"
	"database/sql/driver"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/schema"
)

// toldEngine counts what the engine was told.
type toldEngine struct {
	mu       sync.Mutex
	projects []string
}

func (e *toldEngine) announce(_ context.Context, projectID string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.projects = append(e.projects, projectID)
}

// wantTold waits for the runs and their announcements, then counts.
func (e *toldEngine) wantTold(t *testing.T, env *asyncEnv, want int) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if !env.svc.WaitForRuns(ctx) {
		t.Fatal("the run never ended")
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if len(e.projects) != want {
		t.Fatalf("the engine was told %d times, want %d", len(e.projects), want)
	}
	for _, project := range e.projects {
		if project != asyncProject {
			t.Errorf("told of project %q", project)
		}
	}
}

func listening(env *asyncEnv) *toldEngine {
	engine := &toldEngine{}
	env.svc.SetSchemaAnnouncer(engine.announce)
	return engine
}

// EXC-1612: the engine serves a project's tables from its cache, so a migration it is not told of stays unseen.
func TestMigrationAnnounce_ByHowTheScriptEnded(t *testing.T) {
	for _, tc := range []struct {
		name, version string
		ended         error
		want          int
	}{
		{"applied", "V1", nil, 1},
		{"applied without a version", "", nil, 1},
		{"undone as one transaction", "V1", errors.New("syntax error"), 0},
		{"failed half-way, a statement before it may stay", "", errors.New("syntax error"), 1},
		{"the commit got no answer", "V1", &schema.CommitUnknownError{Cause: driver.ErrBadConn}, 1},
		{"the commit was rolled back", "V1", &schema.CommitRolledBackError{Cause: driver.ErrBadConn}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := newAsyncEnv(t)
			engine := listening(env)
			if _, err := env.apply(tc.version, "CREATE TABLE a (id int)", true); err != nil {
				t.Fatal(err)
			}
			env.session(t).finish <- tc.ended
			engine.wantTold(t, env, tc.want)
		})
	}
}

func TestMigrationAnnounce_ARunThatOutlivesItsAnswerIsToldWhenItEnds(t *testing.T) {
	env := newAsyncEnv(t)
	engine := listening(env)
	rec, err := env.apply("V1", "CREATE TABLE a (id int)", true)
	if err != nil || rec.Status != migrationStatusRunning {
		t.Fatalf("answer %+v, %v", rec, err)
	}
	session := env.session(t)
	<-session.started
	engine.mu.Lock()
	early := len(engine.projects)
	engine.mu.Unlock()
	if early != 0 {
		t.Fatal("told while the script still ran")
	}
	session.finish <- nil
	engine.wantTold(t, env, 1)
}

func TestMigrationAnnounce_TwiceAndAPlanTellNothingMore(t *testing.T) {
	env := newAsyncEnv(t)
	engine := listening(env)
	script := "INSERT INTO t VALUES (1)"
	if plannedState(t, env) != domain.MigrationPending {
		t.Fatal("the version is not pending")
	}
	engine.wantTold(t, env, 0)
	if _, err := env.apply("V1", script, true); err != nil {
		t.Fatal(err)
	}
	env.session(t).finish <- nil
	engine.wantTold(t, env, 1)
	if _, err := env.apply("V1", script, true); !errors.Is(err, ErrMigrationApplied) {
		t.Fatalf("second run: %v", err)
	}
	if plannedState(t, env) != domain.MigrationApplied {
		t.Fatal("the version is not applied")
	}
	engine.wantTold(t, env, 1)
}

func TestMigrationAnnounce_AScriptThatNeverStartedTellsNothing(t *testing.T) {
	env := newAsyncEnv(t)
	engine := listening(env)
	env.svc.open = func(context.Context, *domain.DatabaseInstance) (migrationSession, error) {
		session := newFakeSession()
		session.tagErr = errors.New("no connection")
		return session, nil
	}
	if _, err := env.apply("", "CREATE TABLE a (id int)", true); err != nil {
		t.Fatal(err)
	}
	engine.wantTold(t, env, 0)
}

// The run's own pod is gone: whoever settles it tells the engine, by what the database says.
func TestMigrationAnnounce_ARunEndedByAnotherServer(t *testing.T) {
	for _, tc := range []struct {
		name    string
		outcome schema.TransactionOutcome
		want    int
	}{
		{"it had committed", schema.TransactionCommitted, 1},
		{"it was rolled back", schema.TransactionAborted, 0},
		{"nobody can say", schema.TransactionUnknown, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env, session, rec := committingEnv(t)
			engine := listening(env)
			says := &databaseSays{}
			says.outcome.Store(int32(tc.outcome))
			env.svc.ask = says.ask
			<-session.saveAnswered
			env.die(t, rec.ID)
			session.finish <- nil
			engine.wantTold(t, env, 0)

			env.reap(t, rec.ID)
			engine.wantTold(t, env, tc.want)
			if n, err := env.svc.ReapOnce(context.Background()); n != 0 || err != nil {
				t.Fatalf("second pass settled %d, %v", n, err)
			}
			engine.wantTold(t, env, tc.want)
		})
	}
}

func TestMigrationAnnounce_ADeadRunWithoutAVersionMayHaveLeftSomething(t *testing.T) {
	env, _, rec := reaperEnv(t, false, 2*time.Minute)
	engine := listening(env)
	env.reap(t, rec.ID)
	engine.wantTold(t, env, 1)
}

// The script committed although another server had already settled its record.
func TestMigrationAnnounce_ARunSettledElsewhereThatStillCommitted(t *testing.T) {
	env := newAsyncEnv(t)
	engine := listening(env)
	env.history.table = notRunning{env.table}
	env.svc.heartbeatEvery = 5 * time.Millisecond
	session := newFakeSession()
	session.stopped = &schema.CommitUnknownError{Cause: driver.ErrBadConn}
	env.svc.open = func(context.Context, *domain.DatabaseInstance) (migrationSession, error) { return session, nil }
	if _, err := env.apply("V1", "CREATE TABLE a (id int)", true); err != nil {
		t.Fatal(err)
	}
	engine.wantTold(t, env, 1)
}

func TestMigrationAnnounce_ACommitExplainedLaterIsToldAgain(t *testing.T) {
	for _, tc := range []struct {
		name    string
		outcome schema.TransactionOutcome
		want    int
	}{{"it committed", schema.TransactionCommitted, 1}, {"it was rolled back", schema.TransactionAborted, 0}} {
		t.Run(tc.name, func(t *testing.T) {
			env, database, _ := unknownRun(t)
			engine := listening(env)
			database.outcome.Store(int32(tc.outcome))
			plannedState(t, env)
			plannedState(t, env)
			engine.wantTold(t, env, tc.want)
		})
	}
}

func TestMigrationAnnounce_ACrashedRun(t *testing.T) {
	for _, tc := range []struct {
		name, version string
		want          int
	}{{"as one transaction", "V1", 0}, {"without a version", "", 1}} {
		t.Run(tc.name, func(t *testing.T) {
			env := newAsyncEnv(t)
			engine := listening(env)
			openPanicking(env, true, false)
			if _, err := env.apply(tc.version, "CREATE TABLE a (id int)", true); err != nil {
				t.Fatal(err)
			}
			engine.wantTold(t, env, tc.want)
		})
	}
}

// A bus that hangs, or an announcement that fails, costs the customer neither the answer nor the next migration.
func TestMigrationAnnounce_TheBusNeverHoldsARun(t *testing.T) {
	hang := make(chan struct{})
	for name, announce := range map[string]func(context.Context, string){
		"hangs": func(context.Context, string) { <-hang },
		"fails": func(context.Context, string) { panic("bus") },
	} {
		t.Run(name, func(t *testing.T) {
			env := newAsyncEnv(t)
			env.svc.syncWait = 5 * time.Second
			env.svc.SetSchemaAnnouncer(announce)
			for _, version := range []string{"V1", "V2"} {
				sound := env.svc.open
				env.svc.open = func(ctx context.Context, inst *domain.DatabaseInstance) (migrationSession, error) {
					session, err := sound(ctx, inst)
					session.(*fakeSession).finish <- nil
					return session, err
				}
				rec, err := env.apply(version, "CREATE TABLE a (id int)", false)
				env.svc.open = sound
				if err != nil || rec.Status != migrationStatusApplied {
					t.Fatalf("%s: %+v, %v", version, rec, err)
				}
			}
		})
	}
	close(hang)
}
