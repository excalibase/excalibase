//go:build integration

package duework_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/duework"
	"github.com/excalibase/provisioning-poc/internal/scheduler"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// cronRegistry answers for the "good" and "bad" modules of one project.
type cronRegistry struct{ unreadable, silent atomic.Bool }

func (r *cronRegistry) HasFunction(_, module string) (bool, error) {
	switch {
	case module != "bad":
		return true, nil
	case r.silent.Load():
		return false, errors.New("read not answered")
	case r.unreadable.Load():
		return false, scheduler.ErrRecordUnreadable
	}
	return true, nil
}

// cronRig is two servers sharing one due_work table and one project database.
type cronRig struct {
	t        *testing.T
	db       *sql.DB
	registry *cronRegistry
	servers  []*duework.Dispatcher
}

func newCronRig(t *testing.T, badJobs int) *cronRig {
	store, ctx := platformStore(t), context.Background()
	rig := &cronRig{t: t, db: store.DB(), registry: &cronRegistry{}}
	if err := scheduler.EnsureTables(ctx, rig.db); err != nil {
		t.Fatal(err)
	}
	rig.job("a-bad-first", "bad")
	for i := 1; i < badJobs; i++ {
		rig.job(fmt.Sprintf("b-bad-%02d", i), "bad")
	}
	rig.job("c-good", "good")
	quiet := log.New(io.Discard, "", 0)
	sweeper := scheduler.NewFanout(scheduler.FanoutConfig{
		DB:        func(context.Context, string) (*sql.DB, error) { return rig.db, nil },
		Functions: rig.registry, Logger: quiet,
	})
	handler := duework.NewCronHandler(duework.HandlerConfig{
		Sweeper: sweeper,
		State:   func(context.Context, string) (duework.ProjectState, error) { return duework.ProjectServable, nil },
		Notify:  func(context.Context, string, string, time.Time) error { return nil },
		Safety:  5 * time.Minute, Idle: 5 * time.Minute,
	})
	for _, owner := range []string{"server-a", "server-b"} {
		rig.servers = append(rig.servers, duework.New(duework.Config{Store: store, Owner: owner, Logger: quiet,
			Handlers: map[string]duework.Handler{storage.DueFunctionCron: handler}}))
	}
	if err := store.NotifyDueWork(ctx, storage.DueFunctionCron, "proj_a", time.Now(), time.Now()); err != nil {
		t.Fatal(err)
	}
	return rig
}

func (r *cronRig) exec(query string, args ...any) {
	r.t.Helper()
	if _, err := r.db.Exec(query, args...); err != nil {
		r.t.Fatal(err)
	}
}

func (r *cronRig) job(name, module string) {
	r.exec(`INSERT INTO excalibase.excalibase_cron_jobs (name, project_id, module_name, export_name, args, schedule)
		VALUES ($1, 'proj_a', $2, 'run', '{}', '{"kind":"interval","minutes":1}')`, name, module)
}

// hour moves an hour past in 5 s steps, both servers ticking at once at each.
func (r *cronRig) hour() {
	for range 720 {
		var wg sync.WaitGroup
		for _, server := range r.servers {
			wg.Add(1)
			go func() {
				defer wg.Done()
				server.Tick(context.Background())
			}()
		}
		wg.Wait()
		r.exec(`UPDATE excalibase.excalibase_cron_jobs SET last_enqueued_at = last_enqueued_at - interval '5 seconds'`)
		r.exec(`UPDATE due_work SET due_at = due_at - interval '5 seconds'`)
	}
}

// takeRuns counts the runs queued for a module since the last call.
func (r *cronRig) takeRuns(module string) int {
	r.t.Helper()
	res, err := r.db.Exec(`DELETE FROM excalibase.excalibase_scheduled_functions WHERE module_name = $1`, module)
	if err != nil {
		r.t.Fatal(err)
	}
	n, _ := res.RowsAffected()
	return int(n)
}

func (r *cronRig) failedWalks() (attempts int) {
	r.t.Helper()
	if err := r.db.QueryRow(`SELECT attempts FROM due_work WHERE kind = $1`, storage.DueFunctionCron).Scan(&attempts); err != nil {
		r.t.Fatal(err)
	}
	return attempts
}

// EXC-1368: unreadable records slow no other cron job, and their own jobs run once they read again.
func TestCron_UnreadableRecordsSlowNoOtherJob(t *testing.T) {
	const badJobs = 20
	rig := newCronRig(t, badJobs)
	rig.registry.unreadable.Store(true)
	rig.hour()
	good, bad := rig.takeRuns("good"), rig.takeRuns("bad")
	t.Logf("beside %d unreadable records: good job %d runs in an hour", badJobs, good)
	if good < 55 || good > 61 || bad != 0 {
		t.Fatalf("good job ran %d times and bad jobs %d in an hour, want about 60 and 0", good, bad)
	}
	if n := rig.failedWalks(); n != 0 {
		t.Fatalf("the project's cron row counts %d failed walks, want 0", n)
	}
	rig.registry.unreadable.Store(false)
	rig.hour()
	if bad := rig.takeRuns("bad"); bad < 55*badJobs || bad > 61*badJobs {
		t.Fatalf("%d readable-again jobs ran %d times in an hour", badJobs, bad)
	}
}

// EXC-1368: a platform that does not answer still slows the walk down.
func TestCron_ASilentPlatformSlowsTheWalk(t *testing.T) {
	rig := newCronRig(t, 1)
	rig.registry.silent.Store(true)
	rig.hour()
	// The bad job is first by name, so the walk stops before the good one.
	if good := rig.takeRuns("good"); good != 0 {
		t.Fatalf("good job ran %d times behind a silent read", good)
	}
	if n := rig.failedWalks(); n < 5 || n > 25 {
		t.Fatalf("%d failed walks in an hour, want the back-off's handful", n)
	}
}
