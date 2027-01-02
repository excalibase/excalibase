//go:build integration

package postgres

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// saidLater moves the time of the job's last word.
func (r routeTest) saidLater(project string, by time.Duration) {
	r.t.Helper()
	mustExec(r.t, r.Store, `UPDATE due_work SET said_at = clock_timestamp() + make_interval(secs => $2) WHERE project_id = $1`, project, by.Seconds())
}

// takesBack is today's click, as the release before sends it too: it knows no job. It answers what the customer is told.
func (r routeTest) takesBack(project string) error {
	r.t.Helper()
	inst, err := r.FindByProjectID(project)
	if err != nil {
		r.t.Fatal(err)
	}
	inst.Status = string(domain.StatusPaused)
	return r.UpdateIfStatus(inst, string(domain.StatusPendingDeletion))
}

func (r routeTest) deletes(job storage.RouteJob) (bool, error) {
	r.t.Helper()
	return r.SaveRoute(r.t.Context(), job, func(tx *sql.Tx) error {
		_, err := tx.Exec(`UPDATE database_instances SET status = 'DELETING' WHERE project_id = $1`, job.ProjectID)
		return err
	})
}

// A delete that was taken back stays taken back.
func TestADeleteTakenBackStaysTakenBack(t *testing.T) {
	for _, by := range []time.Duration{0, 100 * time.Millisecond, 5 * time.Second} {
		for _, held := range []bool{false, true} {
			deleteTakenBack(t, by, held)
		}
	}
}

func deleteTakenBack(t *testing.T, by time.Duration, held bool) {
	t.Helper()
	r := routeStore(t)
	r.mustSay("delete", "p", "PENDING_DELETION")
	job := r.firstClaimed("a#1", 1)
	if held {
		mustExec(t, r.Store, `UPDATE due_work SET on_hold = TRUE WHERE project_id = 'p'`)
	}
	r.saidLater("p", by)
	if err := r.takesBack("p"); err != nil {
		t.Fatalf("%s, held %v: the customer was told %v", by, held, err)
	}
	if err := r.takesBack("p"); !errors.Is(err, storage.ErrProjectStatusChanged) {
		t.Errorf("%s, held %v: a second time: %v", by, held, err)
	}
	if back, err := r.TakenBack(t.Context(), job); !back || err != nil {
		t.Errorf("%s, held %v: the job sees %v, %v", by, held, back, err)
	}
	if ok, err := r.deletes(job); ok || !errors.Is(err, storage.ErrTakenBack) || r.status("p") != "PAUSED" {
		t.Errorf("%s, held %v: the next step: %v, %v, the project is %s", by, held, ok, err, r.status("p"))
	}
}

// The same with equal times.
func TestADeleteTakenBackAtTheSameTimeStaysTakenBack(t *testing.T) {
	r := routeStore(t)
	r.mustSay("delete", "p", "PENDING_DELETION")
	job := r.firstClaimed("a#1", 1)
	if err := r.inTx(t.Context(), func(tx *sql.Tx) error {
		var now time.Time
		if err := tx.QueryRow(`SELECT now()`).Scan(&now); err != nil {
			return err
		}
		mustExec(t, r.Store, `UPDATE due_work SET said_at = $1 WHERE project_id = 'p'`, now)
		_, err := tx.Exec(`UPDATE database_instances SET status = 'PAUSED' WHERE project_id = 'p'`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if back, err := r.TakenBack(t.Context(), job); !back || err != nil {
		t.Errorf("the job sees %v, %v", back, err)
	}
}

// Nobody took it back: the click that starts a job and the job's own steps are the job's word.
func TestAJobNobodyTookBackGoesOn(t *testing.T) {
	for _, by := range []time.Duration{0, 100 * time.Millisecond, 5 * time.Second} {
		for _, writes := range []string{"PENDING_DELETION", "PAUSED"} { // a click that changes the state, and one that leaves it
			r := routeStore(t)
			r.mustSay("create", "p", "PAUSED")
			mustExec(t, r.Store, `DELETE FROM due_work`)
			mustExec(t, r.Store, `UPDATE database_instances SET state_since = clock_timestamp() + make_interval(secs => $1)`, by.Seconds())
			r.mustSay("delete", "p", writes)
			job := r.firstClaimed("a#1", 1)
			if back, err := r.TakenBack(t.Context(), job); back || err != nil {
				t.Errorf("%s, %s: the job sees %v, %v", by, writes, back, err)
			}
			r.saidLater("p", by)
			for range 2 { // the step that writes the state, and the one after it
				if ok, err := r.deletes(job); !ok || err != nil {
					t.Errorf("%s, %s: its own step: %v, %v", by, writes, ok, err)
				}
			}
		}
	}
}

// The state that is written last counts.
func TestTheStateWrittenLastCounts(t *testing.T) {
	r := routeStore(t)
	r.mustSay("delete", "p", "PENDING_DELETION")
	job := r.firstClaimed("a#1", 1)
	if err := r.inTx(t.Context(), func(tx *sql.Tx) error {
		if _, err := tx.Exec(`SELECT 1`); err != nil {
			return err
		}
		if ok, err := r.deletes(job); !ok || err != nil {
			t.Errorf("the step: %v, %v", ok, err)
		}
		_, err := tx.Exec(`UPDATE database_instances SET status = 'PAUSED' WHERE project_id = 'p'`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if back, err := r.TakenBack(t.Context(), job); !back || err != nil {
		t.Errorf("the job sees %v, %v", back, err)
	}
}

// A job that was just started is wanted.
func TestAJobJustStartedIsWanted(t *testing.T) {
	r := routeStore(t)
	seedDatabaseRow(t, r.Store, "p")
	if err := r.inTx(t.Context(), func(tx *sql.Tx) error {
		if _, err := tx.Exec(`SELECT 1`); err != nil {
			return err
		}
		mustExec(t, r.Store, `UPDATE database_instances SET status = 'PENDING_DELETION' WHERE project_id = 'p'`)
		_, err := StartRouteTx(t.Context(), tx, storage.RouteJob{ProjectID: "p", OrgID: "o", Route: "delete", Steps: []string{"work", "end"}})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if back, err := r.TakenBack(t.Context(), r.firstClaimed("a#1", 1)); back || err != nil {
		t.Errorf("the job sees %v, %v", back, err)
	}
}

// A cancel that had to wait, for its organization or for the project's row, is a cancel all the same.
func TestACancelThatHadToWaitCounts(t *testing.T) {
	for _, wait := range []string{"org", "row"} {
		for _, later := range []int{0, 1} { // steps of the job that are saved while the cancel waits
			t.Run(fmt.Sprint(wait, later), func(t *testing.T) { cancelThatWaited(t, wait, later) })
		}
	}
}

func cancelThatWaited(t *testing.T, wait string, later int) {
	r := routeStore(t)
	r.state("p", "PENDING_DELETION") // recorded, without a job yet
	inst, err := r.FindByProjectID("p")
	if err != nil {
		t.Fatal(err)
	}
	inst.Status = "PAUSED"
	blocker, err := r.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if wait == "org" {
		mustTx(t, blocker, `SELECT pg_advisory_xact_lock($1, hashtext($2))`, orgProjectLimitLockSpace, inst.OrgID)
	} else {
		mustTx(t, blocker, `SELECT 1 FROM database_instances WHERE project_id = 'p' FOR UPDATE`)
	}
	done := make(chan error, 1)
	go func() { done <- r.UpdateIfStatusWithinOrgLimit(inst, "PENDING_DELETION", 50) }()
	r.waitForAWaiter()
	time.Sleep(20 * time.Millisecond)
	if wait == "org" {
		r.deleteStarted(later)
	} else {
		r.startsDelete(blocker)
		mustTx(t, blocker, `UPDATE due_work SET said_at = clock_timestamp()`)
	}
	if err := blocker.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatalf("the customer is told %v", err)
	}
	mustExec(t, r.Store, `UPDATE due_work SET lease_owner = NULL, lease_expires_at = NULL`)
	ok, err := r.deletes(r.firstClaimed("b#1", 1))
	if ok || r.status("p") != "PAUSED" {
		t.Errorf("the step after the cancel: %v %v, the project is %s", ok, err, r.status("p"))
	}
}

// startsDelete starts the delete of p in tx, as its click does.
func (r routeTest) startsDelete(tx *sql.Tx) {
	r.t.Helper()
	if ok, err := StartRouteTx(r.t.Context(), tx, storage.RouteJob{ProjectID: "p", OrgID: "o", Route: "delete", Steps: []string{"work", "end"}}); !ok || err != nil {
		r.t.Fatal(ok, err)
	}
	mustTx(r.t, tx, `UPDATE database_instances SET status = 'PENDING_DELETION' WHERE project_id = 'p'`)
}

// deleteStarted starts the delete of p in a transaction of its own and, with later 1, saves its first step.
func (r routeTest) deleteStarted(later int) {
	r.t.Helper()
	if err := r.inTx(r.t.Context(), func(tx *sql.Tx) error { r.startsDelete(tx); return nil }); err != nil {
		r.t.Fatal(err)
	}
	if later == 0 {
		return
	}
	job := r.firstClaimed("a#1", 1)
	if ok, err := r.SaveRoute(r.t.Context(), job, func(*sql.Tx) error { return nil }); !ok || err != nil {
		r.t.Fatal(ok, err)
	}
}

func mustTx(t *testing.T, tx *sql.Tx, q string, args ...any) {
	t.Helper()
	if _, err := tx.Exec(q, args...); err != nil {
		t.Fatal(err)
	}
}

// A start inside a savepoint is refused, and nothing is kept.
func TestAStartInsideASavepointIsRefused(t *testing.T) {
	r := routeStore(t)
	seedDatabaseRow(t, r.Store, "p")
	err := r.inTx(t.Context(), func(tx *sql.Tx) error {
		mustTx(t, tx, `SAVEPOINT a`)
		if _, err := StartRouteTx(t.Context(), tx, storage.RouteJob{ProjectID: "p", OrgID: "o", Route: "delete", Steps: []string{"work", "end"}}); err != nil {
			return err
		}
		mustTx(t, tx, `RELEASE SAVEPOINT a`)
		mustTx(t, tx, `UPDATE database_instances SET status = 'PENDING_DELETION' WHERE project_id = 'p'`)
		return nil
	})
	if jobs := r.one(`SELECT count(*) FROM due_work`); err == nil || jobs != "0" || r.status("p") != "ACTIVE" {
		t.Errorf("answered %v, %s jobs, the project is %s", err, jobs, r.status("p"))
	}
}

// Taken back and deleted again, three times.
func TestTakenBackAndDeletedAgain(t *testing.T) {
	for _, by := range []time.Duration{0, 100 * time.Millisecond, 5 * time.Second} {
		r := routeStore(t)
		r.mustSay("delete", "p", "PENDING_DELETION")
		for i := range 3 {
			r.takenBackInRound(i, by)
			r.mustSay("delete", "p", "PENDING_DELETION")
		}
	}
}

func (r routeTest) takenBackInRound(i int, by time.Duration) {
	r.t.Helper()
	job := r.firstClaimed(fmt.Sprintf("a#%d", i), 1)
	if back, err := r.TakenBack(r.t.Context(), job); back || err != nil {
		r.t.Errorf("%s round %d: a fresh delete looks taken back: %v %v", by, i, back, err)
	}
	r.saidLater("p", by)
	if err := r.takesBack("p"); err != nil {
		r.t.Fatal(err)
	}
	if ok, _ := r.deletes(job); ok {
		r.t.Errorf("%s round %d: taken back and it goes on", by, i)
	}
	if i != 1 { // once the old row is cleaned away first
		return
	}
	mustExec(r.t, r.Store, `UPDATE due_work SET lease_owner = NULL, lease_expires_at = NULL`)
	if err := r.EndTakenBack(r.t.Context()); err != nil {
		r.t.Fatal(err)
	}
	if n := r.one(`SELECT count(*)::text FROM due_work`); n != "0" {
		r.t.Errorf("%s: %s rows left", by, n)
	}
}

// The migration down, a click, up twice, with an open delete: what was taken back in between stays taken back, and one nobody took back goes on.
func TestTheWayBackOfTheMigrationKeepsATakeBack(t *testing.T) {
	file := func(way string) string {
		b, err := os.ReadFile("migrations/000226_route_said." + way + ".sql")
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	r := routeStore(t)
	r.mustSay("delete", "p", "PENDING_DELETION")
	r.mustSay("delete", "q", "PENDING_DELETION")
	mustExec(t, r.Store, file("down"))
	if err := r.takesBack("p"); err != nil {
		t.Fatal(err)
	}
	mustExec(t, r.Store, file("up"))
	mustExec(t, r.Store, file("up"))
	for _, job := range r.claimed("a#1", 8) {
		back, err := r.TakenBack(t.Context(), job)
		if err != nil || back != (job.ProjectID == "p") {
			t.Errorf("%s: taken back %v, %v", job.ProjectID, back, err)
		}
	}
}
