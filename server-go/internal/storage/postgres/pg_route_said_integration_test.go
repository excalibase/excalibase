//go:build integration

package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

func (r routeTest) state(project, status string) {
	r.t.Helper()
	seedDatabaseRow(r.t, r.Store, project)
	mustExec(r.t, r.Store, `UPDATE database_instances SET status = $2 WHERE project_id = $1`, project, status)
}

// says is a click: the job, then the project's state, in one transaction.
func (r routeTest) says(route, project, status string, replaces ...string) error {
	r.t.Helper()
	if r.status(project) == "" { // an insert would wait for a take-back that is not committed yet; the click does not
		seedDatabaseRow(r.t, r.Store, project)
	}
	return r.inTx(r.t.Context(), func(tx *sql.Tx) error {
		started, err := StartRouteTx(r.t.Context(), tx, storage.RouteJob{ProjectID: project, OrgID: "o", Route: route, Steps: []string{"work", "end"}}, replaces...)
		if err != nil || !started {
			return err
		}
		_, err = tx.Exec(`UPDATE database_instances SET status = $2 WHERE project_id = $1`, project, status)
		return err
	})
}

// The ways that were compared, on the same rows: do nothing, "the row still says what the click wrote", and the way taken.
func TestTheWaysToSeeThatAJobWasTakenBack(t *testing.T) {
	r := routeStore(t)
	ways := map[string]string{"do nothing": `false`,
		"the status alone": `EXISTS (SELECT 1 FROM database_instances i WHERE i.project_id = due_work.project_id AND i.status <> 'PENDING_DELETION')`,
		"when it was said": takenBack}
	for name, c := range map[string]struct {
		writes []string
		sees   map[string]bool
	}{
		"untouched":                {nil, map[string]bool{}},
		"taken back":               {[]string{`status = 'PAUSED'`}, map[string]bool{"the status alone": true, "when it was said": true}},
		"taken back, asked again":  {[]string{`status = 'PAUSED'`, `status = 'PENDING_DELETION'`}, map[string]bool{"when it was said": true}},
		"a note beside the status": {[]string{`updated_at = now()`, `deletion_error = 'x'`, `tags = '{"a":"b"}'`}, map[string]bool{}},
	} {
		p := strings.ReplaceAll(strings.ReplaceAll(name, " ", "-"), ",", "")
		if err := r.says("delete", p, "PENDING_DELETION"); err != nil {
			t.Fatal(err)
		}
		for _, w := range c.writes {
			mustExec(t, r.Store, `UPDATE database_instances SET `+w+` WHERE project_id = $1`, p)
		}
		for way, sql := range ways {
			if got := r.one(`SELECT `+sql+` FROM due_work WHERE project_id = $1`, p) == "true"; got != c.sees[way] {
				t.Errorf("%s, %s: sees it %v", name, way, got)
			}
		}
	}
}

// A server that lost the project's lease can neither save a step nor end the job once somebody else wrote the state.
func TestAJobTakenBackSavesNothing(t *testing.T) {
	r := routeStore(t)
	for _, p := range []string{"p1", "p2", "p3"} {
		if err := r.says("delete", p, "PENDING_DELETION"); err != nil {
			t.Fatal(err)
		}
	}
	jobs := r.claimed("a#1", 8)
	never := func(*sql.Tx) error { t.Error("its writes ran"); return nil }
	for _, job := range jobs[:2] {
		r.state(job.ProjectID, "PAUSED")
		if back, err := r.TakenBack(t.Context(), job); !back || err != nil {
			t.Errorf("%s: taken back %v, %v", job.ProjectID, back, err)
		}
		if _, err := r.SaveRoute(t.Context(), job, never); !errors.Is(err, storage.ErrTakenBack) {
			t.Errorf("save: %v", err)
		}
		if _, err := r.EndRoute(t.Context(), job, never); !errors.Is(err, storage.ErrTakenBack) {
			t.Errorf("end: %v", err)
		}
	}
	// the third writes the state itself, which is its own word
	own := func(tx *sql.Tx) error {
		_, err := tx.Exec(`UPDATE database_instances SET status = 'DELETING' WHERE project_id = $1`, jobs[2].ProjectID)
		return err
	}
	if ok, err := r.SaveRoute(t.Context(), jobs[2], own); !ok || err != nil {
		t.Fatal(ok, err)
	}
	if back, err := r.TakenBack(t.Context(), jobs[2]); back || err != nil {
		t.Errorf("its own write counts as somebody else's: %v, %v", back, err)
	}
}

// After a delete was taken back on an older version its job is still in the table. The project is free at once, a new click
// begins anew (with none of the old steps), and what nobody asks for again is ended and written down.
func TestAJobTakenBackHoldsNobodyUp(t *testing.T) {
	r := routeStore(t)
	for _, p := range []string{"again", "pause", "idle", "held", "wanted"} {
		if err := r.says("delete", p, "PENDING_DELETION"); err != nil {
			t.Fatal(err)
		}
		mustExec(t, r.Store, `UPDATE due_work SET done = '{work}', due_at = now() + interval '6 days' WHERE project_id = $1`, p)
		if p != "wanted" {
			r.state(p, "ACTIVE")
		}
		if open, err := r.OpenRoute(t.Context(), p); open != (p == "wanted") || err != nil {
			t.Errorf("%s: busy %v, %v", p, open, err)
		}
	}
	mustExec(t, r.Store, `UPDATE due_work SET on_hold = true WHERE project_id = 'held'`)
	if err := errors.Join(r.says("delete", "again", "PENDING_DELETION", "*"), r.says("pause", "pause", "PAUSING", "resume")); err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(r.EndTakenBack(t.Context()), r.EndTakenBack(t.Context())); err != nil {
		t.Fatal(err)
	}
	const rows = `SELECT string_agg(project_id || ' ' || route || ' ' || done::text, ', ' ORDER BY project_id) FROM due_work`
	if got := r.one(rows); got != "again delete {}, held delete {work}, pause pause {}, wanted delete {work}" {
		t.Errorf("left: %s", got)
	}
	if got := r.one(`SELECT string_agg(resource_id || ' ' || details, ', ') FROM audit_log WHERE action = $1`, storage.AuditTakenBack); got != `idle {"done": ["work"], "route": "delete", "undoing": false}` {
		t.Errorf("written down: %s", got)
	}
}

// A server without the project's lease saves the step without return while today's server takes the delete back, 60 times:
// one of the two wins, never both, and neither waits for the other for ever.
func TestTodaysTakeBackAndAStepAtTheSameMoment(t *testing.T) {
	r := routeStore(t)
	won := map[string]int{}
	for i := range 60 {
		p := fmt.Sprint("p", i)
		if err := r.says("delete", p, "PENDING_DELETION"); err != nil {
			t.Fatal(err)
		}
		job := r.firstClaimed(fmt.Sprintf("a#%d", i), 1)
		inst, err := r.FindByProjectID(p)
		if err != nil {
			t.Fatal(err)
		}
		inst.Status = "PAUSED"
		taken := make(chan error, 1)
		go func() {
			taken <- r.UpdateIfStatus(inst, "PENDING_DELETION")
		}()
		time.Sleep(time.Duration(i%12) * 200 * time.Microsecond)
		ok, saved := r.SaveRoute(t.Context(), job, func(tx *sql.Tx) error {
			_, err := tx.Exec(`UPDATE database_instances SET status = 'DELETING' WHERE project_id = $1`, p)
			return err
		})
		back := <-taken
		switch {
		case ok && saved == nil && (errors.Is(back, storage.ErrProjectStatusChanged) || errors.Is(back, storage.ErrProjectDeleting)):
			won["step"]++
		case errors.Is(saved, storage.ErrTakenBack) && back == nil:
			won["customer"]++
		default:
			t.Fatalf("round %d: step %v %v, customer %v", i, ok, saved, back)
		}
		mustExec(t, r.Store, `DELETE FROM due_work WHERE project_id = $1`, p)
	}
	if won["step"] == 0 || won["customer"] == 0 {
		t.Errorf("no race: %v", won)
	}
	t.Log(won)
}

func (r routeTest) mustSay(route, project, status string, replaces ...string) {
	r.t.Helper()
	if err := r.says(route, project, status, replaces...); err != nil {
		r.t.Fatal(err)
	}
}

func (r routeTest) changes(project string, data map[string]string) (changed bool) {
	r.t.Helper()
	if err := r.inTx(r.t.Context(), func(tx *sql.Tx) (err error) {
		changed, err = ChangeRouteTx(r.t.Context(), tx, project, "delete", storage.NoReturnStep, data)
		return err
	}); err != nil {
		r.t.Fatal(err)
	}
	return changed
}

func (r routeTest) status(project string) string {
	r.t.Helper()
	return r.one(`SELECT status FROM database_instances WHERE project_id = $1`, project)
}

// Taken back and asked again on the older version, then "now" or "the backups too" on the new one: the old job, with its old
// steps done, is not woken; the click begins anew, and that job runs.
func TestAChangeDoesNotWakeAJobThatWasTakenBack(t *testing.T) {
	r := routeStore(t)
	r.mustSay("delete", "p", "PENDING_DELETION")
	mustExec(t, r.Store, `UPDATE due_work SET done = '{work}', due_at = now() + interval '6 days' WHERE project_id = 'p'`)
	r.state("p", "PAUSED")
	r.state("p", "PENDING_DELETION")
	if r.changes("p", map[string]string{"now": "yes"}) {
		t.Error("the job that was taken back was changed")
	}
	for range 2 { // the second click joins the new job
		r.mustSay("delete", "p", "PENDING_DELETION")
	}
	jobs := r.claimed("new#1", 8)
	if len(jobs) != 1 || len(jobs[0].Done) != 0 {
		t.Fatalf("anew: %+v", jobs)
	}
	if back, err := r.TakenBack(t.Context(), jobs[0]); back || err != nil {
		t.Errorf("the new job counts as taken back: %v, %v", back, err)
	}
	if !r.changes("p", map[string]string{"now": "yes"}) {
		t.Error("the new job cannot be changed")
	}
}

// Today's take-back is being written while the same delete is asked again or changed: it began before the click and is written
// last. Once it waits for its organization's lock, once it has written and not yet committed.
func TestATakeBackThatWaitedIsStillNewer(t *testing.T) {
	clicks := map[string]func(r routeTest){
		"again": func(r routeTest) { r.mustSay("delete", "p", "PENDING_DELETION") },
		"now":   func(r routeTest) { r.changes("p", map[string]string{"now": "yes"}) },
	}
	for click, do := range clicks {
		for _, written := range []bool{false, true} {
			t.Run(fmt.Sprint(click, ", take-back written ", written), func(t *testing.T) { takeBackThatWaited(t, do, written) })
		}
	}
}

// takeBackThatWaited: today's take-back waits for the organization's lock (or has written and not committed) while the click
// does; once both are in, the job is taken back.
func takeBackThatWaited(t *testing.T, do func(r routeTest), written bool) {
	r := routeStore(t)
	r.mustSay("delete", "p", "PENDING_DELETION")
	inst, err := r.FindByProjectID("p")
	if err != nil {
		t.Fatal(err)
	}
	inst.Status = "PAUSED"
	blocker, err := r.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	if written {
		_, err = blocker.Exec(`UPDATE database_instances SET status = 'PAUSED' WHERE project_id = 'p'`)
		done <- nil
	} else {
		_, err = blocker.Exec(`SELECT pg_advisory_xact_lock($1, hashtext($2))`, orgProjectLimitLockSpace, inst.OrgID)
		go func() { done <- r.UpdateIfStatusWithinOrgLimit(inst, "PENDING_DELETION", 50) }()
		time.Sleep(300 * time.Millisecond)
	}
	if err != nil {
		t.Fatal(err)
	}
	do(r)
	if err := errors.Join(blocker.Commit(), <-done); err != nil {
		t.Fatal(err)
	}
	jobs := r.claimed("new#1", 8)
	if len(jobs) != 1 {
		t.Fatalf("claimed %v", jobs)
	}
	if back, err := r.TakenBack(t.Context(), jobs[0]); !back || err != nil {
		t.Errorf("the project says %s, the customer read 'taken back', and the delete goes on: %v", r.status("p"), err)
	}
}

// From its step without return on, a delete says DELETING, or the step is not saved: with no write, with another state, or when a
// later step says something else. A second click then joins and writes nothing, so no older server can offer to take it back.
func TestNothingIsTakenBackAfterTheStepWithoutReturn(t *testing.T) {
	r := routeStore(t)
	r.mustSay("delete", "p", "PENDING_DELETION")
	job := r.firstClaimed("a#1", 1)
	to := func(status string) func(tx *sql.Tx) error {
		return func(tx *sql.Tx) error {
			_, err := tx.Exec(`UPDATE database_instances SET status = $1 WHERE project_id = 'p'`, status)
			return err
		}
	}
	job.Done = []string{"work", storage.NoReturnStep}
	for name, work := range map[string]func(tx *sql.Tx) error{"no write": nil, "still the seven days": to("PENDING_DELETION"), "another state": to("PAUSED")} {
		if ok, err := r.SaveRoute(t.Context(), job, work); ok || err == nil || r.status("p") != "PENDING_DELETION" {
			t.Errorf("%s: saved %v, %v, the project says %s", name, ok, err, r.status("p"))
		}
	}
	if got := r.one(`SELECT done::text FROM due_work`); got != "{}" {
		t.Errorf("done %s", got)
	}
	if ok, err := r.SaveRoute(t.Context(), job, to("DELETING")); !ok || err != nil {
		t.Fatal(ok, err)
	}
	r.afterTheStepWithoutReturn(t, job, to)
}

// afterTheStepWithoutReturn: a second click joins and writes nothing, today's take-back is refused, the job goes on, and a later
// step may not put the project back among those that can be kept.
func (r routeTest) afterTheStepWithoutReturn(t *testing.T, job storage.RouteJob, to func(status string) func(tx *sql.Tx) error) {
	r.mustSay("delete", "p", "PENDING_DELETION")
	inst, err := r.FindByProjectID("p")
	if err != nil {
		t.Fatal(err)
	}
	inst.Status = "PAUSED"
	if err := r.UpdateIfStatus(inst, "PENDING_DELETION"); err == nil || r.status("p") != "DELETING" {
		t.Errorf("today's take-back after a second click: %v, the project says %s", err, r.status("p"))
	}
	if back, err := r.TakenBack(t.Context(), job); back || err != nil {
		t.Errorf("the second click stopped the job: %v, %v", back, err)
	}
	job.Done = append(job.Done, "end")
	if ok, err := r.SaveRoute(t.Context(), job, to("PENDING_DELETION")); ok || err == nil {
		t.Errorf("a later step puts the project back among those that can be kept: %v, %v", ok, err)
	}
	if ok, err := r.SaveRoute(t.Context(), job, nil); !ok || err != nil {
		t.Errorf("a later step without a write: %v, %v", ok, err)
	}
}

// Staff hold a delete; the real claimer of a server without the kind, on the real table: no delete gets the project, also not one
// asked again after a take-back; the take-back itself goes through; let go, the delete runs.
func TestAHeldDeleteIsHeldForTodaysWayToo(t *testing.T) {
	r := routeStore(t)
	r.mustSay("delete", "p", "PENDING_DELETION")
	mustExec(t, r.Store, `UPDATE due_work SET on_hold = true WHERE project_id = 'p'`)
	c := &service.OpenJobClaimer{Inner: service.NewAdvisoryOperationClaimer(r.LifecycleLock), Open: r.OpenRoute, Held: r.HeldRoute, Older: func(context.Context) (bool, error) { return false, nil }}
	gets := func(when string, op service.ProjectOperation, want bool) {
		t.Helper()
		release, claimed, err := c.Claim(t.Context(), "p", op)
		if claimed != want || err != nil {
			t.Errorf("%s, %s: gets the project %v, %v", when, op, claimed, err)
		}
		if claimed {
			release()
		}
	}
	gets("held", service.OperationDeletion, false)
	gets("held", service.OperationDeletionChange, false)
	gets("held", service.OperationDeletionBack, true)
	r.state("p", "PAUSED")
	gets("held and taken back", service.OperationResume, true)
	gets("held and taken back", service.OperationDeletion, false)
	mustExec(t, r.Store, `UPDATE due_work SET on_hold = false WHERE project_id = 'p'`)
	gets("let go", service.OperationDeletion, true)
}
