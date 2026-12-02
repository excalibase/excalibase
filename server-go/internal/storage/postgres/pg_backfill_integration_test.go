//go:build integration

package postgres

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/backfill"
)

func newBackfill(project, table string) backfill.Job {
	return backfill.Job{ProjectID: project, Statement: "UPDATE " + table + " SET a = 1", CreatedBy: "u1", Pause: 250 * time.Millisecond,
		Plan: backfill.Plan{Key: "id", BatchSize: 500, Statement: backfill.Statement{Schema: "public", Table: table, Set: "a = 1", Targets: []string{"a"}}}}
}

func TestBackfillJobs_RoundTripAndProjectScoping(t *testing.T) {
	jobs := NewBackfillJobs(testStore(t).db)
	ctx := context.Background()
	created, err := jobs.Create(ctx, newBackfill("p1", "orders"))
	if err != nil {
		t.Fatal(err)
	}
	if created.ID == "" || created.Progress.Status != backfill.StatusRunning || created.Plan.BatchSize != 500 || created.Pause != 250*time.Millisecond {
		t.Fatalf("%+v", created)
	}
	if _, err := jobs.Get(ctx, "p2", created.ID); !errors.Is(err, backfill.ErrJobNotFound) {
		t.Fatalf("another project read the job: %v", err)
	}
	if err := jobs.RequestStop(ctx, "p2", created.ID); !errors.Is(err, backfill.ErrJobNotFound) {
		t.Fatalf("another project stopped the job: %v", err)
	}
	if stop, _ := jobs.StopRequested(ctx, created.ID); stop {
		t.Fatal("the job was stopped from another project")
	}
	list, _ := jobs.List(ctx, "p2")
	if len(list) != 0 {
		t.Fatalf("listed %d jobs of another project", len(list))
	}
}

func TestBackfillJobs_OneLiveJobPerTable(t *testing.T) {
	jobs := NewBackfillJobs(testStore(t).db)
	ctx := context.Background()
	first, err := jobs.Create(ctx, newBackfill("p1", "orders"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := jobs.Create(ctx, newBackfill("p1", "orders")); !errors.Is(err, backfill.ErrJobActive) {
		t.Fatalf("got %v", err)
	}
	if _, err := jobs.Create(ctx, newBackfill("p2", "orders")); err != nil {
		t.Fatalf("another project: %v", err)
	}
	if err := jobs.Save(ctx, first.ID, backfill.Progress{Status: backfill.StatusDone, Rows: 10}); err != nil {
		t.Fatal(err)
	}
	if _, err := jobs.Create(ctx, newBackfill("p1", "orders")); err != nil {
		t.Fatalf("a finished job frees the table: %v", err)
	}
}

func TestBackfillJobs_StopResumeAndProgress(t *testing.T) {
	jobs := NewBackfillJobs(testStore(t).db)
	ctx := context.Background()
	job, _ := jobs.Create(ctx, newBackfill("p1", "orders"))
	if _, err := jobs.Reopen(ctx, "p1", job.ID); !errors.Is(err, backfill.ErrNotResumable) {
		t.Fatalf("a running job cannot be resumed: %v", err)
	}
	progress := backfill.Progress{Status: backfill.StatusStopped, First: "1", Last: "500", HasLast: true, End: "2500", Rows: 500, Batches: 1}
	if err := jobs.Save(ctx, job.ID, progress); err != nil {
		t.Fatal(err)
	}
	if err := jobs.RequestStop(ctx, "p1", job.ID); err != nil {
		t.Fatal(err)
	}
	reopened, err := jobs.Reopen(ctx, "p1", job.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got := reopened.Plan.UpdateSQL(true); !strings.Contains(got, "SET a = 1 WHERE") {
		t.Fatalf("a reopened job lost its statement: %s", got)
	}
	if reopened.StopRequested || reopened.Progress.Status != backfill.StatusRunning || reopened.Progress.Last != "500" || !reopened.Progress.HasLast || reopened.Progress.Rows != 500 {
		t.Fatalf("resume must keep its place and clear the stop: %+v", reopened)
	}
	if _, err := jobs.Reopen(ctx, "p1", "bf-missing"); !errors.Is(err, backfill.ErrJobNotFound) {
		t.Fatalf("got %v", err)
	}
}

func TestBackfillJobs_ClaimStaleTakesOnlyLiveAbandonedJobs(t *testing.T) {
	store := testStore(t)
	jobs := NewBackfillJobs(store.db)
	ctx := context.Background()
	stale, _ := jobs.Create(ctx, newBackfill("p1", "a"))
	fresh, _ := jobs.Create(ctx, newBackfill("p1", "b"))
	done, _ := jobs.Create(ctx, newBackfill("p1", "c"))
	_ = jobs.Save(ctx, done.ID, backfill.Progress{Status: backfill.StatusDone})
	if _, err := store.db.ExecContext(ctx, `UPDATE backfill_jobs SET updated_at = now() - interval '10 minutes' WHERE id IN ($1, $2)`, stale.ID, done.ID); err != nil {
		t.Fatal(err)
	}
	claimed, err := jobs.ClaimStale(ctx, time.Minute)
	if err != nil || len(claimed) != 1 || claimed[0].ID != stale.ID {
		t.Fatalf("claimed %+v %v (fresh %s)", claimed, err, fresh.ID)
	}
	if got := claimed[0].Plan.UpdateSQL(false); !strings.Contains(got, "SET a = 1") {
		t.Fatalf("a recovered job lost its statement: %s", got)
	}
	again, _ := jobs.ClaimStale(ctx, time.Minute)
	if len(again) != 0 {
		t.Fatal("a claimed job is touched so another process does not take it")
	}
}
