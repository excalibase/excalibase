//go:build integration

package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math/rand/v2"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/storage"
)

// Two take-backs and a step in the same moment: one of the three wins.
func TestTwoTakeBacksAndAStepAtOnce(t *testing.T) {
	r := routeStore(t)
	won := map[string]int{}
	for i := range 120 {
		p := fmt.Sprint("p", i)
		r.mustSay("delete", p, "PENDING_DELETION")
		job := r.firstClaimed(fmt.Sprintf("a#%d", i), 1)
		r.saidLater(p, []time.Duration{0, 100 * time.Millisecond, 5 * time.Second}[i%3])
		inst, err := r.FindByProjectID(p)
		if err != nil {
			t.Fatal(err)
		}
		inst.Status = "PAUSED"
		var wg sync.WaitGroup
		back := make([]error, 2)
		for n := range back {
			mine := *inst
			wg.Add(1)
			go func() { defer wg.Done(); back[n] = r.UpdateIfStatus(&mine, "PENDING_DELETION") }()
		}
		time.Sleep(time.Duration(i%15) * time.Millisecond)
		ok, saved := r.SaveRoute(context.Background(), job, func(tx *sql.Tx) error {
			_, err := tx.Exec(`UPDATE database_instances SET status = 'DELETING' WHERE project_id = $1`, p)
			return err
		})
		wg.Wait()
		yes := 0
		for _, e := range back {
			if e == nil {
				yes++
			}
		}
		switch {
		case ok && saved == nil && yes == 0 && r.status(p) == "DELETING":
			won["step"]++
		case !ok && errors.Is(saved, storage.ErrTakenBack) && yes == 1 && r.status(p) == "PAUSED":
			won["customer"]++
		default:
			t.Fatalf("round %d: step %v %v, take-backs %v, status %s", i, ok, saved, back, r.status(p))
		}
		mustExec(t, r.Store, `DELETE FROM due_work WHERE project_id = $1`, p)
	}
	t.Log(won)
}

// Two deletes at once over a job that was taken back: one job, wanted, and the project waits for its deletion.
func TestTwoDeletesAtOnceAfterATakeBack(t *testing.T) {
	r := routeStore(t)
	for i := range 40 {
		p := fmt.Sprint("p", i)
		r.mustSay("delete", p, "PENDING_DELETION")
		old := r.firstClaimed(fmt.Sprintf("a#%d", i), 1)
		r.saidLater(p, time.Duration(i%3)*3*time.Second)
		if err := r.takesBack(p); err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		errs := make([]error, 2)
		for n := range errs {
			wg.Add(1)
			go func() { defer wg.Done(); errs[n] = r.says("delete", p, "PENDING_DELETION") }()
		}
		ok, _ := r.deletes(old)
		wg.Wait()
		if ok || errors.Join(errs...) != nil {
			t.Fatalf("round %d: the old job %v, clicks %v", i, ok, errs)
		}
		job := r.firstClaimed(fmt.Sprintf("b#%d", i), 1)
		if job.ProjectID != p {
			t.Fatalf("claimed %s", job.ProjectID)
		}
		if b, err := r.TakenBack(t.Context(), job); b || err != nil || r.status(p) != "PENDING_DELETION" {
			t.Fatalf("round %d: taken back %v %v, %s", i, b, err, r.status(p))
		}
		mustExec(t, r.Store, `DELETE FROM due_work WHERE project_id = $1`, p)
	}
}

// stepsUntil is one server that claims the delete of p, does its step and sweeps, until the step is saved or stop is closed.
// It answers how often it had the job.
func (r routeTest) stepsUntil(stop <-chan struct{}, server, p string) (had int64) {
	for n := 0; ; n++ {
		select {
		case <-stop:
			return had
		default:
		}
		jobs, err := r.ClaimRoutes(context.Background(), storage.RouteClaim{Owner: fmt.Sprintf("%s-%d", server, n), Lease: time.Minute, Limit: 1, PerOrg: 5, Spare: 4,
			SecondDeath: time.Minute, ThirdDeath: time.Hour, Known: map[string][]string{"delete": {"work", "end"}}})
		if err != nil {
			r.t.Error(err)
			return had
		}
		for _, j := range jobs {
			had++
			time.Sleep(time.Duration(rand.IntN(120)) * time.Millisecond)
			if ok, _ := r.SaveRoute(context.Background(), j, func(tx *sql.Tx) error {
				_, err := tx.Exec(`UPDATE database_instances SET status = 'DELETING' WHERE project_id = $1`, p)
				return err
			}); ok {
				return had
			}
		}
		_ = r.EndTakenBack(context.Background())
	}
}

// clicksInTurn takes the delete of p back and orders it again in turn, and answers what the customer was told last.
func (r routeTest) clicksInTurn(p string) string {
	said := "delete"
	for n := range 5 {
		_, _ = r.db.Exec(`UPDATE due_work SET said_at = clock_timestamp() + make_interval(secs => $2) WHERE project_id = $1 AND said_at >= (SELECT state_since FROM database_instances WHERE project_id = $1)`, p, rand.Float64()*3)
		time.Sleep(time.Duration(rand.IntN(4)) * time.Millisecond)
		if n%2 == 0 {
			if err := r.takesBack(p); err != nil {
				return "too late"
			}
			said = "kept"
			continue
		}
		if err := r.says("delete", p, "PENDING_DELETION"); err != nil {
			r.t.Errorf("%s, delete again: %v", p, err)
		}
		said = "delete"
	}
	return said
}

// One customer deletes and takes back in turn while two servers claim, step and sweep. What they said last stands.
func TestManyClicksBesideTwoServersKeepTheLastWord(t *testing.T) {
	r := routeStore(t)
	told := map[string]int{}
	var had atomic.Int64
	for i := range 40 {
		p := fmt.Sprint("p", i)
		r.mustSay("delete", p, "PENDING_DELETION")
		stop := make(chan struct{})
		var servers sync.WaitGroup
		for s := range 2 {
			servers.Add(1)
			go func() { defer servers.Done(); had.Add(r.stepsUntil(stop, fmt.Sprintf("s%d#%d", s, i), p)) }()
		}
		said := r.clicksInTurn(p)
		time.Sleep(150 * time.Millisecond)
		close(stop)
		servers.Wait()
		if got := r.status(p); said == "kept" && got != "PAUSED" {
			t.Errorf("round %d: told it is kept, it is %s", i, got)
		}
		told[said]++
		mustExec(t, r.Store, `DELETE FROM due_work`)
	}
	if told["kept"] == 0 || had.Load() == 0 {
		t.Errorf("nothing was kept, or no server ever had the job: %v, %d times", told, had.Load())
	}
	t.Log(told, had.Load())
}

// Deleted again while the take-back is not saved yet: the click joins, the take-back ends the job, nothing is removed.
func TestADeleteAgainBesideAnOpenTakeBack(t *testing.T) {
	r := routeStore(t)
	r.mustSay("delete", "p", "PENDING_DELETION")
	job := r.firstClaimed("a#1", 1)
	r.saidLater("p", 5*time.Second)
	tx, err := r.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	mustTx(t, tx, `UPDATE database_instances SET status = 'PAUSED' WHERE project_id = 'p'`)
	if err := r.says("delete", "p", "PENDING_DELETION"); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if ok, err := r.deletes(job); ok || r.status("p") != "PAUSED" {
		t.Errorf("%v %v %s", ok, err, r.status("p"))
	}
}

// A click that is not saved yet when the queue stops: the stop does not wait for it, staff see it, and it runs after their yes.
func TestAClickNotSavedYetAtTheStop(t *testing.T) {
	r := routeStore(t)
	stopped := func(c *storage.RouteClaim) { c.Stopped, c.GoOn = true, []string{"pause"} }
	tx, err := r.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := StartRouteTx(t.Context(), tx, storage.RouteJob{ProjectID: "p", OrgID: "o", Route: "pause", Steps: []string{"work", "end"}}); err != nil {
		t.Fatal(err)
	}
	if got := r.claimed("a#1", 8, stopped); len(got) != 0 {
		t.Errorf("claimed %+v", got)
	}
	before, err := r.RouteQueue(t.Context())
	if err := errors.Join(err, tx.Commit()); err != nil {
		t.Fatal(err)
	}
	after, err := r.RouteQueue(t.Context())
	if got := r.claimed("a#2", 8, stopped); err != nil || len(got) != 0 {
		t.Errorf("it runs without the yes: %+v, %v", got, err)
	}
	if ok, err := r.AcceptRoutes(t.Context(), before.Before); ok || err != nil {
		t.Errorf("an old page is accepted: %v %v", ok, err)
	}
	if ok, err := r.AcceptRoutes(t.Context(), after.Before); !ok || err != nil || len(r.claimed("a#3", 8)) != 1 {
		t.Errorf("after the yes: %v %v", ok, err)
	}
}

// Clicks after the stop run, those before it wait; after the yes of staff a second stop holds all of them again.
func TestStopYesAndStopAgain(t *testing.T) {
	r := routeStore(t)
	stopped := func(c *storage.RouteClaim) { c.Stopped, c.GoOn = true, []string{"pause"} }
	r.mustStart("pause", "old", "o")
	mustExec(t, r.Store, `UPDATE due_work SET begun_at = clock_timestamp() + interval '1 hour'`)
	if got := r.claimed("a#1", 8, stopped); len(got) != 0 {
		t.Errorf("%+v", got)
	}
	var wg sync.WaitGroup
	for _, p := range []string{"n1", "n2", "n1"} {
		wg.Add(1)
		go func() { defer wg.Done(); _ = r.start("pause", p, "o"+p, nil) }()
	}
	wg.Wait()
	if got := r.claimed("a#2", 8, stopped); len(got) != 2 {
		t.Errorf("the new clicks: %+v", got)
	}
	q, _ := r.RouteQueue(t.Context())
	if ok, err := r.AcceptRoutes(t.Context(), q.Before); !ok || err != nil || q.Before.Jobs != 1 {
		t.Errorf("accept %v %v %+v", ok, err, q.Before)
	}
	mustExec(t, r.Store, `UPDATE due_work SET lease_owner = NULL, lease_expires_at = NULL`)
	if got := r.claimed("a#3", 8, stopped); len(got) != 0 {
		t.Errorf("the second stop lets run: %+v", got)
	}
	if q, _ := r.RouteQueue(t.Context()); q.Before.Jobs != 3 {
		t.Errorf("staff see %d of 3", q.Before.Jobs)
	}
}

// The migrations down and up with open jobs, and clicks of the release before in between.
func TestTheQueuesMigrationsDownAndUpWithOpenJobs(t *testing.T) {
	for _, to := range []uint{225, 224, 223, 221} {
		t.Run(fmt.Sprint(to), func(t *testing.T) {
			ownServer(t)
			downAndUpWithOpenJobs(t, routeStore(t), to)
		})
	}
}

func downAndUpWithOpenJobs(t *testing.T, r routeTest, to uint) {
	t.Helper()
	r.mustSay("delete", "p", "PENDING_DELETION")
	r.mustSay("delete", "q", "PENDING_DELETION")
	mustExec(t, r.Store, `INSERT INTO due_work (kind, project_id, due_at) VALUES ('backup', 'p', now())`)
	if err := r.migrateTo(to); err != nil {
		t.Fatal(err)
	}
	mustExec(t, r.Store, `UPDATE database_instances SET status = 'PAUSED' WHERE project_id = 'p'`)
	if err := errors.Join(r.migrateToLatest(), r.migrateToLatest()); err != nil {
		t.Fatal(err)
	}
	for _, job := range r.claimed("a#1", 8) {
		if back, err := r.TakenBack(t.Context(), job); err != nil || back != (job.ProjectID == "p") {
			t.Errorf("%s taken back %v %v", job.ProjectID, back, err)
		}
	}
	mustExec(t, r.Store, `UPDATE database_instances SET status = 'DELETING' WHERE project_id = 'q'`)
	mustExec(t, r.Store, `DELETE FROM due_work WHERE kind = 'project'`)
	r.mustSay("delete", "z", "PENDING_DELETION")
	r.saidLater("z", 5*time.Second)
	if err := r.takesBack("z"); err != nil {
		t.Fatal(err)
	}
	if back, err := r.TakenBack(t.Context(), r.firstClaimed("b#1", 1)); !back || err != nil {
		t.Errorf("after the way back and forward: %v %v", back, err)
	}
}

// The migration waits for a long transaction on due_work; a click beside it is not lost.
func TestTheQueuesMigrationBehindALongTransaction(t *testing.T) {
	ownServer(t)
	r := routeStore(t)
	r.mustSay("delete", "p", "PENDING_DELETION")
	seedDatabaseRow(t, r.Store, "q")
	if err := r.migrateTo(225); err != nil {
		t.Fatal(err)
	}
	mustExec(t, r.Store, `ALTER TABLE due_work DROP COLUMN said_at`)
	long, err := r.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	mustTx(t, long, `UPDATE due_work SET updated_at = now()`)
	migrated, clicked := make(chan error, 1), make(chan error, 1)
	go func() { migrated <- r.migrateToLatest() }()
	time.Sleep(time.Second)
	go func() {
		_, err := r.db.Exec(`UPDATE database_instances SET status = 'PAUSED' WHERE project_id = 'q'`)
		clicked <- err
	}()
	select {
	case err := <-migrated:
		t.Errorf("the migration did not wait: %v", err)
	case <-time.After(time.Second):
	}
	if err := long.Rollback(); err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(<-migrated, <-clicked); err != nil || r.status("q") != "PAUSED" {
		t.Errorf("after the long transaction: %v, the project is %s", err, r.status("q"))
	}
}
