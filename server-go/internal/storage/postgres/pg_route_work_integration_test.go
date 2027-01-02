//go:build integration

package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

type routeTest struct {
	*Store
	t *testing.T
}

func routeStore(t *testing.T) routeTest { return routeTest{dueStore(t), t} }

func (r routeTest) start(route, project, org string, data map[string]string, replaces ...string) error {
	r.t.Helper()
	return r.inTx(r.t.Context(), func(tx *sql.Tx) error {
		_, err := StartRouteTx(r.t.Context(), tx, storage.RouteJob{ProjectID: project, OrgID: org, Route: route, Steps: []string{"work", "end"}, Data: data}, replaces...)
		return err
	})
}

func (r routeTest) mustStart(route, project, org string) {
	r.t.Helper()
	if err := r.start(route, project, org, nil); err != nil {
		r.t.Fatal(err)
	}
}

func (r routeTest) claimed(owner string, limit int, change ...func(*storage.RouteClaim)) []storage.RouteJob {
	r.t.Helper()
	steps := []string{"close", "work", "end"}
	claim := storage.RouteClaim{Owner: owner, Lease: time.Minute, Limit: limit, PerOrg: 5, Spare: 4, SecondDeath: time.Minute, ThirdDeath: time.Hour,
		Known: map[string][]string{"pause": steps, "resume": steps, "delete": steps, "create": steps}}
	for _, c := range change {
		c(&claim)
	}
	// What was made due just now is due for the claim too.
	soon := func() bool {
		return r.one(`SELECT EXISTS (SELECT 1 FROM due_work WHERE due_at > clock_timestamp() AND due_at < clock_timestamp() + interval '2 seconds')`) == "true"
	}
	for {
		for soon() {
			time.Sleep(5 * time.Millisecond)
		}
		jobs, err := r.ClaimRoutes(r.t.Context(), claim)
		if err != nil {
			r.t.Fatal(err)
		}
		if len(jobs) > 0 || !soon() {
			return jobs
		}
	}
}

// firstClaimed is for a test that goes on with the job it asked for.
func (r routeTest) firstClaimed(owner string, limit int) storage.RouteJob {
	r.t.Helper()
	jobs := r.claimed(owner, limit)
	if len(jobs) == 0 {
		r.t.Fatalf("%s asked for up to %d jobs and got none; the table holds: %s", owner, limit,
			r.one(`SELECT COALESCE(string_agg(project_id || ' due ' || due_at || ' lease until ' || COALESCE(lease_expires_at::text, 'none'), '; '), 'no job') FROM due_work`))
	}
	return jobs[0]
}

func (r routeTest) one(q string, args ...any) (s string) {
	r.t.Helper()
	if err := r.db.QueryRowContext(r.t.Context(), q, args...).Scan(&s); err != nil && !errors.Is(err, sql.ErrNoRows) {
		r.t.Fatal(err)
	}
	return s
}

func TestAClickJoinsReplacesOrIsRefused(t *testing.T) {
	r := routeStore(t)
	r.mustStart("restore", "p", "o")
	for name, c := range map[string]struct {
		route    string
		data     map[string]string
		replaces []string
		want     error
	}{
		"the same again":        {"restore", nil, nil, nil},
		"another backup":        {"restore", map[string]string{"backup": "b2"}, nil, ErrRouteBusy},
		"pause over a restore":  {"pause", nil, []string{"resume"}, ErrRouteBusy},
		"create over a restore": {"create", nil, nil, ErrRouteBusy},
	} {
		if err := r.start(c.route, "p", "o", c.data, c.replaces...); !errors.Is(err, c.want) {
			t.Errorf("%s: %v, want %v", name, err, c.want)
		}
	}
	if err := r.start("delete", "p", "o", nil, "*"); !errors.Is(err, ErrRouteBusy) || r.one(`SELECT route FROM due_work WHERE project_id = 'p'`) != storage.RestoreRoute {
		t.Errorf("a delete leaves a restore alone: %v", err)
	}
	r.mustStart("create", "q", "o")
	if err := r.start("delete", "q", "o", nil, "*"); err != nil || r.one(`SELECT route FROM due_work WHERE project_id = 'q'`) != "delete" {
		t.Errorf("a delete takes over everything else: %v", err)
	}
	if err := r.start("", "p", "o", nil); err == nil {
		t.Error("a job without a route is taken")
	}
}

func TestOnlyADeleteSeesTheDataOfTheJobBefore(t *testing.T) {
	r := routeStore(t)
	r.mustStart("pause", "p", "o")
	for _, step := range []struct {
		route, replaces, want string
	}{{"resume", "pause", `{}`}, {"pause", "resume", `{}`}, {"delete", "*", `{"was.backup": "first"}`}} {
		if _, err := r.db.Exec(`UPDATE due_work SET data = '{"backup": "first"}'`); err != nil {
			t.Fatal(err)
		}
		if err := r.start(step.route, "p", "o", nil, step.replaces); err != nil {
			t.Fatal(err)
		}
		if got := r.one(`SELECT data FROM due_work`); got != step.want {
			t.Errorf("%s begins with %s, want %s", step.route, got, step.want)
		}
	}
}

func TestALateHolderOfARouteCanDoNothing(t *testing.T) {
	r := routeStore(t)
	r.mustStart("pause", "p", "o")
	late := r.claimed("s#1", 8)[0]
	if _, err := r.db.Exec(`UPDATE due_work SET lease_expires_at = now() - interval '1 second'`); err != nil {
		t.Fatal(err)
	}
	now := r.claimed("s#2", 8)
	if len(now) != 1 || now[0].Number <= late.Number || now[0].Attempts != 2 {
		t.Fatalf("the next holder: %+v", now)
	}
	ran := false
	saved, err := r.SaveRoute(t.Context(), late, func(*sql.Tx) error { ran = true; return nil })
	ended, err2 := r.EndRoute(t.Context(), late, func(*sql.Tx) error { ran = true; return nil })
	back, err3 := r.PutBackRoute(t.Context(), late, 0, "")
	longer, err4 := r.ExtendRoute(t.Context(), late, time.Minute)
	if saved || ended || back || longer || ran || errors.Join(err, err2, err3, err4) != nil {
		t.Errorf("saved %v, ended %v, back %v, extended %v, wrote %v: %v", saved, ended, back, longer, ran, errors.Join(err, err2, err3, err4))
	}
}

func TestSharesAndPlaces(t *testing.T) {
	r := routeStore(t)
	for i := range 20 {
		r.mustStart("create", fmt.Sprint("big", i), "big")
	}
	r.mustStart("create", "small", "small")
	first := r.claimed("a#1", 8)
	if len(first) != 6 || !slices.ContainsFunc(first, func(j storage.RouteJob) bool { return j.ProjectID == "small" }) {
		t.Errorf("%d rows, want 5 of the big one and the small one", len(first))
	}
	if again := r.claimed("b#1", 8); len(again) != 0 {
		t.Errorf("%d more over all servers", len(again))
	}
}

// Two servers with 8 places; the first 16 of 200 customers hang. From then on their kind has at most half of a server.
func TestARouteThatHangsLeavesHalfThePlaces(t *testing.T) {
	r := routeStore(t)
	for i := range 200 {
		r.mustStart("pause", fmt.Sprint("p", i), fmt.Sprint("o", i))
	}
	first := append(r.claimed("a#1", 8), r.claimed("b#1", 8)...)
	if len(first) != 16 {
		t.Fatalf("%d in the first round, want 16", len(first))
	}
	for _, j := range first {
		j.Hung = true
		if ok, err := r.PutBackRoute(t.Context(), j, 0, "silent"); !ok || err != nil {
			t.Fatal(ok, err)
		}
	}
	if n := len(r.claimed("a#2", 8)); n != 4 {
		t.Errorf("%d places for a kind that hangs, want 4", n)
	}
	r.mustStart("resume", "well", "well")
	if got := r.claimed("a#3", 4); len(got) != 1 || got[0].ProjectID != "well" {
		t.Errorf("the healthy one has no place: %v", got)
	}
	// one that goes on is no longer counted, and when all did, the kind has every place again
	job := r.claimed("b#2", 1)[0]
	if ok, err := r.SaveRoute(t.Context(), job, nil); !ok || err != nil || r.one(`SELECT hung FROM due_work WHERE project_id = $1`, job.ProjectID) != "false" {
		t.Error("a finished step leaves the mark")
	}
	if _, err := r.db.Exec(`UPDATE due_work SET hung = FALSE`); err != nil {
		t.Fatal(err)
	}
	if n := len(r.claimed("c#1", 8)); n != 8 {
		t.Errorf("%d places after the outage, want 8", n)
	}
}

func TestOneCustomersHangingJobsDoNotCountForTheOthers(t *testing.T) {
	r := routeStore(t)
	for i := range 6 {
		r.mustStart("pause", fmt.Sprint("bad", i), "bad")
	}
	if _, err := r.db.Exec(`UPDATE due_work SET hung = TRUE, updated_at = now(), due_at = now() + interval '1 hour'`); err != nil {
		t.Fatal(err)
	}
	for i := range 8 {
		r.mustStart("pause", fmt.Sprint("p", i), fmt.Sprint("o", i))
	}
	if n := len(r.claimed("a#1", 8)); n != 8 {
		t.Errorf("%d places, want 8", n)
	}
}

func (r routeTest) change(until string, data map[string]string) (ok bool) {
	r.t.Helper()
	if err := r.inTx(r.t.Context(), func(tx *sql.Tx) (err error) {
		ok, err = ChangeRouteTx(r.t.Context(), tx, "p", "delete", until, data)
		return err
	}); err != nil {
		r.t.Fatal(err)
	}
	return ok
}

func TestAnOpenRouteIsChanged(t *testing.T) {
	r := routeStore(t)
	now := map[string]string{"now": "yes"}
	if r.change("work", now) {
		t.Error("changed what is not there")
	}
	r.mustStart("delete", "p", "o")
	if _, err := r.db.Exec(`UPDATE due_work SET due_at = now() + interval '7 days'`); err != nil {
		t.Fatal(err)
	}
	if !r.change("work", now) || r.one(`SELECT due_at < clock_timestamp() + interval '2 seconds' AND data = '{"now": "yes"}' FROM due_work`) != "true" {
		t.Error("asleep: not woken")
	}
	job := r.claimed("a#1", 1)[0]
	if !r.change("work", now) || r.one(`SELECT lease_owner FROM due_work`) != "a#1" {
		t.Error("the same again took the job from its server")
	}
	if !r.change("work", map[string]string{"backups": "keep"}) || r.one(`SELECT attempts || COALESCE(lease_owner, ' free') FROM due_work`) != "0 free" {
		t.Error("another choice left the job with a server that read the old one")
	}
	if ok, err := r.PutBackRoute(t.Context(), job, time.Hour, ""); ok || err != nil {
		t.Error("that server put it back to sleep", err)
	}
}

func TestAnOpenRouteIsNotChangedTooLateNorItsDeathsForgotten(t *testing.T) {
	r := routeStore(t)
	r.mustStart("delete", "p", "o")
	if _, err := r.db.Exec(`UPDATE due_work SET done = '{work}'`); err != nil {
		t.Fatal(err)
	}
	if r.change("work", map[string]string{"backups": "drop"}) {
		t.Error("changed after the step without return")
	}
	// two servers died with it: a click does not make it fresh
	if _, err := r.db.Exec(`UPDATE due_work SET done = '{}', attempts = 2, lease_owner = 'dead', lease_expires_at = now() - interval '1 second'`); err != nil {
		t.Fatal(err)
	}
	if !r.change("work", map[string]string{"backups": "drop"}) || r.one(`SELECT attempts || COALESCE(lease_owner, ' free') || (lease_expires_at IS NOT NULL) FROM due_work`) != "2 freetrue" {
		t.Error("the deaths are forgotten")
	}
}

// Our database was away for longer than the lease. The server is alive and still has the job as it read it, but meanwhile the
// customer chose something else, with or without another server at the job. Whatever it writes late changes nothing at all.
func TestAServerWhoseLeaseRanOutDoesNotUndoAChange(t *testing.T) {
	ctx := t.Context()
	taken := func(r routeTest) { r.claimed("b#1", 1) }
	chosen := func(r routeTest) {
		if !r.change("work", map[string]string{"backups": "drop", "now": "yes"}) {
			r.t.Fatal("the click was refused")
		}
	}
	replaced := func(r routeTest) {
		if err := r.start("restore", "p", "o", nil, "*"); err != nil {
			r.t.Fatal(err)
		}
	}
	for name, meanwhile := range map[string][]func(routeTest){
		"chosen": {chosen}, "taken, then chosen": {taken, chosen}, "chosen, then taken": {chosen, taken}, "taken": {taken}, "another route": {replaced},
	} {
		for what, late := range map[string]func(r routeTest, job storage.RouteJob) (bool, error){
			"save": func(r routeTest, job storage.RouteJob) (bool, error) { return r.SaveRoute(ctx, job, nil) },
			"put back": func(r routeTest, job storage.RouteJob) (bool, error) {
				return r.PutBackRoute(ctx, job, 7*24*time.Hour, "")
			},
			"end":     func(r routeTest, job storage.RouteJob) (bool, error) { return r.EndRoute(ctx, job, nil) },
			"extend":  func(r routeTest, job storage.RouteJob) (bool, error) { return r.ExtendRoute(ctx, job, time.Hour) },
			"give up": func(r routeTest, job storage.RouteJob) (bool, error) { return false, r.FreeClaim(ctx, job.Owner) },
		} {
			t.Run(name+"/"+what, func(t *testing.T) { lateAfter(t, meanwhile, late) })
		}
	}
}

func lateAfter(t *testing.T, meanwhile []func(routeTest), late func(r routeTest, job storage.RouteJob) (bool, error)) {
	t.Helper()
	r := routeStore(t)
	if err := r.start("delete", "p", "o", map[string]string{"backups": "keep"}); err != nil {
		t.Fatal(err)
	}
	job := r.claimed("a#1", 1)[0]
	if _, err := r.db.Exec(`UPDATE due_work SET lease_expires_at = now() - interval '1 second'`); err != nil {
		t.Fatal(err)
	}
	for _, step := range meanwhile {
		step(r)
	}
	const row = `SELECT COALESCE(max(to_jsonb(due_work)::text), 'gone') FROM due_work`
	before := r.one(row)
	if ok, err := late(r, job); ok || err != nil {
		t.Errorf("the late server wrote the row: %v, %v", ok, err)
	}
	if after := r.one(row); after != before {
		t.Errorf("before %s\nafter  %s", before, after)
	}
}

func TestADeleteIsTakenBackOnlyBeforeItsStepWithoutReturn(t *testing.T) {
	r := routeStore(t)
	r.mustStart("delete", "p", "o")
	back := func() (ok bool) {
		if err := r.inTx(t.Context(), func(tx *sql.Tx) (err error) {
			ok, err = TakeBackRouteTx(t.Context(), tx, "p", "delete", "work")
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return ok
	}
	if _, err := r.db.Exec(`UPDATE due_work SET done = '{work}'`); err != nil {
		t.Fatal(err)
	}
	if back() {
		t.Error("taken back too late")
	}
	if _, err := r.db.Exec(`UPDATE due_work SET done = '{}'`); err != nil {
		t.Fatal(err)
	}
	last, _, err := r.Numbers(t.Context())
	if !back() || err != nil {
		t.Error("not taken back", err)
	}
	if after, _, _ := r.Numbers(t.Context()); after <= last {
		t.Error("the number did not grow, so a crash after it could not be noticed")
	}
}

func TestAStepThatRemovesItsOwnJobIsRefused(t *testing.T) {
	r := routeStore(t)
	r.mustStart("delete", "p", "o")
	job := r.claimed("a#1", 1)[0]
	gone := func(tx *sql.Tx) error { _, err := tx.Exec(`DELETE FROM due_work WHERE project_id = 'p'`); return err }
	if ok, err := r.SaveRoute(t.Context(), job, gone); ok || err == nil || r.one(`SELECT count(*) FROM due_work`) != "1" {
		t.Errorf("saved %v, %v", ok, err)
	}
	if ok, err := r.EndRoute(t.Context(), job, gone); !ok || err != nil {
		t.Errorf("the end: %v, %v", ok, err)
	}
}

var errGone = errors.New("gone")

// resumeClick saves its job, lets between happen, and then writes the project's status.
func (r routeTest) resumeClick(p string, between func()) error {
	return r.inTx(context.Background(), func(tx *sql.Tx) error {
		if _, err := StartRouteTx(context.Background(), tx, storage.RouteJob{ProjectID: p, OrgID: "o", Route: "resume", Steps: []string{"work"}}, "pause"); err != nil {
			return err
		}
		between()
		res, err := tx.Exec(`UPDATE database_instances SET status = 'RESUMING' WHERE project_id = $1`, p)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return errGone
		}
		return nil
	})
}

// waitForAWaiter returns once a session of this test's database waits for another one's lock.
func (r routeTest) waitForAWaiter() {
	for end := time.Now().Add(2 * time.Minute); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		var waiting int
		if err := r.db.QueryRow(`SELECT count(*) FROM pg_stat_activity WHERE wait_event_type = 'Lock' AND datname = current_database()`).Scan(&waiting); err != nil {
			r.t.Error(err)
			return
		}
		if waiting > 0 {
			return
		}
	}
	r.t.Error("nobody waits for the click")
}

// Today's delete and a click lock the project's job first, both of them, so the one that comes second waits and neither fails.
func TestTodaysDeleteAndAClickDoNotBlockEachOther(t *testing.T) {
	r := routeStore(t)
	for i := range 20 {
		p := fmt.Sprint("p", i)
		if err := r.Create(&domain.DatabaseInstance{ProjectID: p, ProjectName: p, OrgID: "o", OwnerID: "u", DBType: domain.PostgreSQL, Status: "ACTIVE", Namespace: p}); err != nil {
			t.Fatal(err)
		}
		r.mustStart("pause", p, "o")
		gone := make(chan error, 1)
		remove := func() { go func() { gone <- r.Delete(p) }() }
		between := func() {}
		if i == 0 { // the delete begins while the click is between its two writes; afterwards they just race
			between = func() { remove(); r.waitForAWaiter() }
		} else {
			remove()
		}
		if err := r.resumeClick(p, between); err != nil && !errors.Is(err, errGone) {
			t.Errorf("%s: click: %v", p, err)
		}
		if err := <-gone; err != nil {
			t.Errorf("%s: delete: %v", p, err)
		}
	}
	if left := r.one(`SELECT count(*) FROM due_work`); left != "0" {
		t.Errorf("%s jobs without a project are left", left)
	}
}

// A server that stops in the middle of a save or of the end leaves the job as it was, and the next one gets it.
func TestAServerThatStopsInsideASaveLeavesTheJobAsItWas(t *testing.T) {
	r := routeStore(t)
	r.mustStart("pause", "p", "o")
	r.mustStart("pause", "neighbour", "o2")
	if got := r.claimed("s#0", 8); len(got) != 2 {
		t.Fatalf("claimed %+v", got)
	}
	stop := func(tx *sql.Tx) error {
		var session int
		if err := tx.QueryRow(`SELECT pg_backend_pid()`).Scan(&session); err != nil {
			return err
		}
		_, err := r.seed().Exec(`SELECT pg_terminate_backend($1)`, session)
		return err
	}
	for name, save := range map[string]func(storage.RouteJob) (bool, error){
		"the save": func(j storage.RouteJob) (bool, error) {
			j.Done = []string{"work"}
			return r.SaveRoute(t.Context(), j, stop)
		},
		"the end": func(j storage.RouteJob) (bool, error) { return r.EndRoute(t.Context(), j, stop) },
	} {
		if _, err := r.db.Exec(`UPDATE due_work SET attempts = 0, lease_expires_at = now() - interval '1 second' WHERE project_id = 'p'`); err != nil {
			t.Fatal(err)
		}
		job := r.claimed("s#"+name, 8)
		if len(job) != 1 || job[0].ProjectID != "p" {
			t.Fatalf("%s: the next server gets %+v", name, job)
		}
		if ok, err := save(job[0]); ok || err == nil {
			t.Errorf("%s: a stopped server saved: %v, %v", name, ok, err)
		}
		if got := r.one(`SELECT done::text || lease_owner FROM due_work WHERE project_id = 'p'`); got != "{}s#"+name {
			t.Errorf("%s: left %q", name, got)
		}
	}
	if got := r.one(`SELECT lease_owner FROM due_work WHERE project_id = 'neighbour'`); got != "s#0" {
		t.Errorf("the other customer's job has changed hands: %q", got)
	}
}

// A customer deletes at the very moment a server claims the job before: that server gets the delete only with a claim that
// has looked at it, so not one it may not run now.
func TestAClickBesideAClaimIsNotHandedOutUnseen(t *testing.T) {
	r := routeStore(t)
	r.manySleepers()
	stopped := func(c *storage.RouteClaim) { c.Stopped, c.GoOn = true, []string{"pause"} }
	r.claimed("a", 8, stopped)
	for i := range 150 {
		p := fmt.Sprint("p", i)
		r.mustStart("pause", p, p)
		clicked := make(chan error, 1)
		go func() { clicked <- r.start("delete", p, p, nil, "*") }()
		got := r.claimed(fmt.Sprintf("a#%d", i), 8, stopped)
		if err := <-clicked; err != nil {
			t.Fatal(err)
		}
		if len(got) != 0 && got[0].Route != "pause" {
			t.Fatalf("round %d: a delete was handed out while only a pause may run: %+v", i, got)
		}
		if _, err := r.db.Exec(`DELETE FROM due_work WHERE project_id = $1`, p); err != nil {
			t.Fatal(err)
		}
	}
}

func TestWhileTheDatabaseIsOlderOnlyNewClicksGoOn(t *testing.T) {
	r := routeStore(t)
	r.mustStart("create", "before", "o1")
	stopped := func(c *storage.RouteClaim) { c.Stopped, c.GoOn = true, []string{"create"} }
	if got := r.claimed("a#1", 8, stopped); len(got) != 0 {
		t.Errorf("a job from before runs: %v", got)
	}
	r.mustStart("create", "new", "o2")
	r.mustStart("delete", "gone", "o3")
	got := r.claimed("a#2", 8, stopped)
	if len(got) != 1 || got[0].ProjectID != "new" || got[0].Number < 1_000_000_000_000 {
		t.Errorf("claimed %+v", got)
	}
	if err := r.Accepted(t.Context()); err != nil {
		t.Fatal(err)
	}
	if n := len(r.claimed("a#3", 8)); n != 2 {
		t.Errorf("%d go on after staff said so, want 2", n)
	}
}

// The other due work of the same server claims under the same name and gets no answer. What it gives back is its own kind
// only: the project's job stays with the server that runs it.
func TestALostClaimOfOtherWorkLeavesARunningJobAlone(t *testing.T) {
	r := routeStore(t)
	r.mustStart("delete", "p", "o")
	job := r.claimed("s#1", 8)[0]
	away, cut := context.WithCancel(t.Context())
	cut()
	if _, err := r.ClaimDueWork(away, job.Owner, time.Now(), time.Minute, 8, []string{storage.DueBackup}); err == nil {
		t.Fatal("the claim got its answer")
	}
	if got := r.one(`SELECT lease_owner || ' ' || attempts FROM due_work WHERE project_id = 'p'`); got != "s#1 1" {
		t.Errorf("the running job has %q", got)
	}
	if ok, err := r.SaveRoute(t.Context(), job, nil); !ok || err != nil {
		t.Errorf("its server cannot save any more: %v, %v", ok, err)
	}
}

func TestFreeClaimAndOpenTooLong(t *testing.T) {
	r := routeStore(t)
	r.mustStart("pause", "stuck", "o1")
	r.mustStart("delete", "asleep", "o2")
	for _, j := range r.claimed("a#1", 8) {
		if j.ProjectID == "asleep" {
			j.Asleep = true
			if ok, err := r.PutBackRoute(t.Context(), j, 7*24*time.Hour, ""); !ok || err != nil {
				t.Fatal(ok, err)
			}
		}
	}
	if err := r.FreeClaim(t.Context(), "a#1"); err != nil || r.one(`SELECT attempts FROM due_work WHERE project_id = 'stuck'`) != "0" {
		t.Errorf("not given back as if never claimed: %v", err)
	}
	if _, err := r.db.Exec(`UPDATE due_work SET moved_at = moved_at - interval '2 hours'`); err != nil {
		t.Fatal(err)
	}
	if got, err := r.OpenTooLong(t.Context(), time.Hour); err != nil || !slices.Equal(got, []string{"stuck"}) {
		t.Errorf("open too long: %v, %v", got, err)
	}
}
