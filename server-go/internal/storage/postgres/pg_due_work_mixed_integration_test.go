//go:build integration

package postgres

import (
	"context"
	"fmt"
	"io"
	"log"
	"sync"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/duework"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// olderClaim is the claim of the release before: one statement, and one name for every claim of a server.
const olderClaim = `
	UPDATE due_work SET lease_owner = 'older', lease_expires_at = now() + interval '2 minutes', attempts = attempts + 1,
		wake_due = NULL, rearm_due = NULL, updated_at = now()
	WHERE (kind, project_id) IN (
		SELECT kind, project_id FROM due_work
		WHERE due_at <= now() AND (lease_expires_at IS NULL OR lease_expires_at <= now())
		  AND kind IN ('function_tasks', 'function_cron', 'backup')
		ORDER BY due_at LIMIT 32 FOR UPDATE SKIP LOCKED)
	RETURNING kind, project_id`

type ranRows struct {
	mu   sync.Mutex
	runs map[string]int
	by   map[string]int
}

func (r *ranRows) add(server, kind, project string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.runs[kind+"/"+project]++
	r.by[server]++
}

func (r *ranRows) Handle(_ context.Context, w storage.DueWork) duework.Outcome {
	r.add("newer", w.Kind, w.ProjectID)
	return duework.Outcome{Next: time.Now().Add(time.Hour)}
}

func claimAsOlder(t *testing.T, store *Store) (rows [][2]string) {
	res, err := store.db.Query(olderClaim)
	if err != nil {
		t.Error(err)
		return nil
	}
	defer res.Close()
	for res.Next() {
		var kind, project string
		if err := res.Scan(&kind, &project); err != nil {
			t.Error(err)
		}
		rows = append(rows, [2]string{kind, project})
	}
	return rows
}

// runAsOlder ends the rows it holds and claims until the older server finds no more.
func runAsOlder(t *testing.T, store *Store, ran *ranRows, rows [][2]string) {
	for ; len(rows) > 0; rows = claimAsOlder(t, store) {
		for _, row := range rows {
			ran.add("older", row[0], row[1])
			ok, err := store.CompleteDueWork(context.Background(), row[0], row[1], "older", time.Now().Add(time.Hour), time.Now())
			if err != nil || !ok {
				t.Errorf("the older server could not end %v: %v %v", row, ok, err)
			}
		}
	}
}

// dueAndFree counts the rows of known kinds that still wait for a server.
func dueAndFree(t *testing.T, store *Store) (n int) {
	if err := store.db.QueryRow(`SELECT count(*) FROM due_work WHERE kind <> 'project' AND lease_owner IS NULL AND due_at <= now()`).Scan(&n); err != nil {
		t.Error(err)
	}
	return n
}

// During an update an older server and a newer one share the table: every row of today's kinds runs exactly once,
// and a kind neither knows stays as it was.
func TestAnOlderServerBesideThisOneRunsNoRowTwice(t *testing.T) {
	store, ctx, now := dueStore(t), context.Background(), time.Now()
	kinds := []string{storage.DueFunctionTasks, storage.DueFunctionCron, storage.DueBackup}
	const rows = 399
	for i := range rows {
		if err := store.SeedDueWork(ctx, kinds[i%3], fmt.Sprint("p", i), now.Add(-time.Minute), now); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.SeedDueWork(ctx, "project", "later", now.Add(-time.Minute), now); err != nil {
		t.Fatal(err)
	}
	ran := &ranRows{runs: map[string]int{}, by: map[string]int{}}
	handlers := map[string]duework.Handler{}
	for _, kind := range kinds {
		handlers[kind] = ran
	}
	newer := duework.New(duework.Config{Store: store, Owner: "newer", Handlers: handlers, Logger: log.New(io.Discard, "", 0)})
	held := claimAsOlder(t, store)
	newer.Tick(ctx) // while the older server holds its first rows
	var wg sync.WaitGroup
	wg.Add(1)
	go func() { defer wg.Done(); runAsOlder(t, store, ran, held) }()
	for stop := time.Now().Add(time.Minute); dueAndFree(t, store) > 0 && time.Now().Before(stop); {
		newer.Tick(ctx)
	}
	wg.Wait()
	for key, n := range ran.runs {
		if n != 1 {
			t.Errorf("%s ran %d times", key, n)
		}
	}
	if len(ran.runs) != rows || ran.by["older"] == 0 || ran.by["newer"] == 0 {
		t.Errorf("%d of %d rows ran, older %d, newer %d", len(ran.runs), rows, ran.by["older"], ran.by["newer"])
	}
	var untouched int
	if err := store.db.QueryRow(`SELECT count(*) FROM due_work WHERE kind = 'project' AND lease_owner IS NULL AND attempts = 0 AND last_error = ''`).Scan(&untouched); err != nil || untouched != 1 {
		t.Errorf("the unknown kind was touched: %d, %v", untouched, err)
	}
}
