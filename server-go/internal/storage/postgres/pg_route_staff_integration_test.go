//go:build integration

package postgres

import (
	"database/sql"
	"fmt"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/storage"
)

// Staff hold a job while a server is at it: the server can save nothing more, no server takes it, and no death is counted.
func TestAHoldTakesTheJobFromItsServer(t *testing.T) {
	r := routeStore(t)
	r.mustStart("delete", "p", "o")
	job := r.firstClaimed("a#1", 8)
	found, running, err := r.HoldRoute(t.Context(), "p")
	if !found || !running || err != nil {
		t.Fatal(found, running, err)
	}
	if ok, err := r.SaveRoute(t.Context(), job, nil); ok || err != nil {
		t.Errorf("the server saved a step of a held job: %v", err)
	}
	if ok, err := r.PutBackRoute(t.Context(), job, 0, ""); ok || err != nil {
		t.Errorf("the server gave a held job back: %v", err)
	}
	if got := r.claimed("b#1", 8); len(got) != 0 {
		t.Errorf("a held job was handed out: %+v", got)
	}
	if found, running, err := r.HoldRoute(t.Context(), "p"); !found || running || err != nil {
		t.Errorf("held twice: %v %v %v", found, running, err)
	}
	if ok, err := r.StartRoute(t.Context(), "p"); !ok || err != nil {
		t.Fatal(ok, err)
	}
	if got := r.claimed("b#2", 8); len(got) != 1 || got[0].Attempts != 1 {
		t.Errorf("let go: %+v", got)
	}
	r.noJobNoClick(t)
}

// noJobNoClick: staff can neither hold nor start a project that has no job.
func (r routeTest) noJobNoClick(t *testing.T) {
	if found, _, err := r.HoldRoute(t.Context(), "nobody"); found || err != nil {
		t.Error("a project without a job was held")
	}
	if ok, err := r.StartRoute(t.Context(), "nobody"); ok || err != nil {
		t.Error("a project without a job was started")
	}
}

// "Start" sends a job that rests after three deaths on its way, and never shortens the seven days before a delete.
func TestStartWakesWhatRestsAndNotTheSevenDays(t *testing.T) {
	r := routeStore(t)
	r.mustStart("pause", "dead", "o")
	r.mustStart("delete", "days", "o")
	mustExec(t, r.Store, `UPDATE due_work SET attempts = 3, lease_owner = 'gone#1', lease_expires_at = now() - interval '1 minute' WHERE project_id = 'dead'`)
	mustExec(t, r.Store, `UPDATE due_work SET due_at = now() + interval '7 days', moved_at = now() + interval '7 days' WHERE project_id = 'days'`)
	if got := r.claimed("a#1", 8); len(got) != 0 {
		t.Fatalf("claimed %+v", got)
	}
	for _, p := range []string{"dead", "days"} {
		if ok, err := r.StartRoute(t.Context(), p); !ok || err != nil {
			t.Fatal(ok, err)
		}
	}
	if got := r.claimed("a#2", 8); len(got) != 1 || got[0].ProjectID != "dead" {
		t.Errorf("claimed %+v, want the dead one only", got)
	}
}

// Staff say yes to what they saw. One job gone and one new gives the same number of jobs; customers go on clicking meanwhile.
func TestStaffAcceptOnlyWhatTheySaw(t *testing.T) {
	r := routeStore(t)
	accept := func(seen storage.QueueBefore) bool {
		t.Helper()
		ok, err := r.AcceptRoutes(t.Context(), seen)
		if err != nil {
			t.Fatal(err)
		}
		return ok
	}
	before := func() storage.QueueBefore {
		t.Helper()
		q, err := r.RouteQueue(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		return q.Before
	}
	r.mustStart("pause", "old1", "o")
	r.mustStart("delete", "old2", "o")
	if accept(storage.QueueBefore{}) {
		t.Error("accepted though nothing is stopped")
	}
	stopped := func(c *storage.RouteClaim) { c.Stopped, c.GoOn = true, []string{"create"} }
	r.claimed("a#1", 8, stopped)
	saw := before()
	if saw.Jobs != 2 {
		t.Fatalf("staff see %+v", saw)
	}
	r.mustStart("create", "new", "o2")
	r.claimed("a#2", 8, stopped)
	if now := before(); now != saw {
		t.Errorf("a customer's new click changed what staff look at: %+v, %+v", saw, now)
	}
	mustExec(t, r.Store, `UPDATE due_work SET project_id = 'other', number = nextval('route_number') WHERE project_id = 'old1'`)
	if accept(saw) {
		t.Error("one gone and one new: accepted unseen")
	}
	saw = before()
	if _, _, err := r.HoldRoute(t.Context(), "old2"); err != nil {
		t.Fatal(err)
	}
	if accept(saw) {
		t.Error("another one of the staff held a job meanwhile: accepted unseen")
	}
	if !accept(before()) || accept(before()) {
		t.Error("the right answer was refused, or taken twice")
	}
	if got := r.claimed("a#3", 8); len(got) != 1 || got[0].ProjectID != "other" {
		t.Errorf("after the yes: %+v; the held one stays", got)
	}
}

// The page is short however long the queue is, and shows no data of a job.
func TestTheQueuesPage(t *testing.T) {
	r := routeStore(t)
	if q, err := r.RouteQueue(t.Context()); err != nil || q.Open != 0 || q.Jobs != nil || q.StoppedAt != nil {
		t.Errorf("empty: %+v, %v", q, err)
	}
	mustExec(t, r.Store, `INSERT INTO due_work (kind, project_id, route, org_id, steps, due_at, begun_at, moved_at)
		SELECT 'project', 'p' || i, 'pause', 'o', '{work}', now(), now(), now() - interval '2 hours' FROM generate_series(1, 3000) i`)
	q, err := r.RouteQueue(t.Context())
	if err != nil || q.Open != 3000 || len(q.Jobs) != queuePage {
		t.Errorf("%d open, %d shown, %v", q.Open, len(q.Jobs), err)
	}
}

func TestTheQueuesTroubles(t *testing.T) {
	r := routeStore(t)
	for _, p := range []string{"fine", "stuck", "kept", "dead", "asleep"} {
		r.mustStart("pause", p, "o")
	}
	mustExec(t, r.Store, `UPDATE due_work SET moved_at = now() - interval '61 minutes' WHERE project_id IN ('stuck', 'kept')`)
	mustExec(t, r.Store, `UPDATE due_work SET on_hold = true, updated_at = moved_at WHERE project_id = 'kept'`)
	mustExec(t, r.Store, `UPDATE due_work SET attempts = 3 WHERE project_id = 'dead'`)
	mustExec(t, r.Store, `UPDATE due_work SET moved_at = now() + interval '7 days' WHERE project_id = 'asleep'`)
	mustExec(t, r.Store, `INSERT INTO audit_log (action, project_id, timestamp) VALUES ($1, 'back', now()), ($1, 'long ago', now() - interval '25 hours')`, storage.AuditTakenBack)
	got, err := r.QueueTroubles(t.Context(), time.Hour)
	if s := fmt.Sprint(got); err != nil || s != "[{back taken_back} {dead deaths} {kept held} {stuck stuck}]" {
		t.Errorf("%s, %v", s, err)
	}
}

// A held job taken back twice: the second take-back answers false and changes nothing, as for a job nobody holds.
func TestASecondTakeBackOfAHeldJobChangesNothing(t *testing.T) {
	r := routeStore(t)
	r.mustSay("delete", "p", "PENDING_DELETION")
	if found, _, err := r.HoldRoute(t.Context(), "p"); !found || err != nil {
		t.Fatal(found, err)
	}
	if !r.takeBack("p") {
		t.Fatal("the first take-back of a held job answered false")
	}
	if r.takeBack("p") {
		t.Error("a second take-back of the same held job answered true")
	}
	if held, err := r.RefusesDelete(t.Context(), "p"); !held || err != nil {
		t.Errorf("after two take-backs: held %v, %v", held, err)
	}
	if n := r.one(`SELECT count(*) FROM due_work WHERE project_id = 'p'`); n != "1" {
		t.Errorf("after two take-backs: %s rows, want the held one", n)
	}
	r.mustSay("delete", "p", "PENDING_DELETION", "*")
	if !r.takeBack("p") {
		t.Error("a new delete of a held job could not be taken back")
	}
}

// takeBack takes the project's delete back in a transaction of its own and answers what the take-back answered.
func (r routeTest) takeBack(project string) (back bool) {
	r.t.Helper()
	if err := r.inTx(r.t.Context(), func(tx *sql.Tx) (err error) {
		back, err = TakeBackRouteTx(r.t.Context(), tx, project, "delete", storage.NoReturnStep)
		return err
	}); err != nil {
		r.t.Fatal(err)
	}
	return back
}
