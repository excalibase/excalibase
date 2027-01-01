//go:build integration

package duework_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lib/pq"

	"github.com/excalibase/provisioning-poc/internal/duework"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/storage/postgres"
)

// admin is a way to the server beside the test's own database.
func (r *rig) admin() (*sql.DB, string) {
	r.t.Helper()
	name := r.ask(`SELECT current_database()`)
	db, err := sql.Open("postgres", strings.Replace(r.dsn, "/"+name, "/postgres", 1))
	if err != nil {
		r.t.Fatal(err)
	}
	r.t.Cleanup(func() { _ = db.Close() })
	return db, name
}

// databaseAway takes our own database away for that long.
func (r *rig) databaseAway(long time.Duration) {
	r.t.Helper()
	admin, name := r.admin()
	allow := func(yes bool) {
		if _, err := admin.Exec(fmt.Sprintf(`ALTER DATABASE %s ALLOW_CONNECTIONS %v`, pq.QuoteIdentifier(name), yes)); err != nil {
			r.t.Fatal(err)
		}
	}
	allow(false)
	for end := time.Now().Add(long); time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
		_, _ = admin.Exec(`SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname = $1`, name)
	}
	allow(true)
}

func TestAMachineDiesWithTheOnlyDisk(t *testing.T) {
	r := newRig(t)
	r.must(`UPDATE machines SET up = false WHERE name = 'm1'`)
	for _, p := range []string{"del", "pau", "res", "resu"} {
		r.ready(p)
	}
	r.must(`DELETE FROM world WHERE project = 'resu' AND thing = 'database'`)
	// a create that had its disk on the machine
	r.mustClick("create", "cre", "o1")
	r.must(`UPDATE due_work SET done = '{names,vault,disk}', data = '{"disk":"d"}' WHERE project_id = 'cre'`)
	r.must(`INSERT INTO world VALUES ('cre', 'newdisk', 'd', 'm1'), ('cre', 'secret', 'a', ''), ('cre', 'secret', 'b', '')`)
	r.mustClick("delete", "del", "o2")
	r.mustClick("pause", "pau", "o3")
	r.mustClick("restore", "res", "o4")
	r.mustClick("resume", "resu", "o5")
	// 30 more of other customers wait for the same machine: they must not take the places of healthy ones
	for i := range 30 {
		p := fmt.Sprint("w", i)
		r.ready(p)
		r.mustClick("pause", p, "ow"+p)
	}
	start(t, r.dsn, "a", "PLACES=2")
	r.wait("cre", "READY")
	r.wait("res", "READY")
	r.mustClick("create", "healthy", "oh")
	r.wait("healthy", "READY")
	for p, status := range map[string]string{"del": "DELETE_ASKED", "pau": "PAUSE_ASKED", "resu": "RESUME_ASKED"} {
		until(t, p+" waits for its machine", func() bool { return strings.Contains(r.row(p), "away") })
		if got, row := r.status(p), r.row(p); got != status || !strings.Contains(row, "failures=0") {
			t.Errorf("%s with its machine away: %s, job %q", p, got, row)
		}
	}
	if m := r.diskMachine("cre", "newdisk"); m != "m2" {
		t.Errorf("the create went on on %q", m)
	}
	r.must(`UPDATE machines SET up = true WHERE name = 'm1'`)
	r.wait("del", "GONE")
	r.wait("pau", "PAUSED")
	r.wait("resu", "READY")
	r.want("del", "")
	if r.ask(`SELECT count(*) FROM world WHERE project = 'pau' AND thing = 'backup'`) != "1" {
		t.Error("paused without its last backup")
	}
}

// A restore fails three times while the old database's machine is away: it waits, then the old one is back and the customer is told.
func TestARestoreThatFailsThreeTimesBringsTheOldDatabaseBack(t *testing.T) {
	r := newRig(t)
	r.ready("p")
	r.must(`UPDATE machines SET up = false WHERE name = 'm1'`)
	r.mustClick("restore", "p", "o")
	start(t, r.dsn, "a", "FAIL=swap:3:error")
	until(t, "turned round, and waiting for the machine", func() bool {
		row := r.row("p")
		return strings.Contains(row, "undoing=true") && strings.Contains(row, "machine is away")
	})
	if r.status("p") != "RESTORE_ASKED" {
		t.Errorf("ended while the old database was away: %s", r.status("p"))
	}
	r.must(`UPDATE machines SET up = true WHERE name = 'm1'`)
	r.wait("p", "RESTORE_FAILED")
	if r.ask(`SELECT told FROM status WHERE project = 'p'`) == "" {
		t.Error("nobody told the customer")
	}
	r.want("p", standing)
}

// The cluster is away twice while every kind of route is under way: nothing is turned round, nothing is counted, and all
// end as if nothing had been.
func TestAnOutageOfTheClusterChangesNoEnd(t *testing.T) {
	r := newRig(t)
	ends := map[string]string{"create": "READY", "delete": "GONE", "pause": "PAUSED", "resume": "READY", "restore": "READY"}
	r.must(`INSERT INTO machines VALUES ('cluster', false)`)
	for name := range ends {
		if name != "create" {
			r.ready(name)
		}
		r.mustClick(name, name, "o-"+name)
	}
	r.must(`DELETE FROM world WHERE project = 'resume' AND thing IN ('database', 'port')`)
	r.slow = 200 * time.Millisecond
	defer run(r.server("a", r.runner(r.store), noWitness{}))()
	waiting := `SELECT count(*) FROM due_work WHERE last_error LIKE '%a service of ours does not answer%'`
	until(t, "all wait for the cluster", func() bool { return r.ask(waiting) == fmt.Sprint(len(ends)) })
	r.must(`UPDATE due_work SET due_at = clock_timestamp() WHERE lease_owner IS NULL`)
	r.must(`UPDATE machines SET up = true WHERE name = 'cluster'`)
	until(t, "one has got on", func() bool { return r.ask(`SELECT count(*) FROM due_work WHERE done <> '{}'`) != "0" })
	r.must(`UPDATE machines SET up = false WHERE name = 'cluster'`)
	until(t, "one has met it in the middle", func() bool { return r.ask(waiting+` AND done <> '{}'`) != "0" })
	r.must(`UPDATE machines SET up = true WHERE name = 'cluster'`)
	for name, end := range ends {
		r.wait(name, end)
	}
	if n := r.ask(`SELECT max(((row)::due_work).failures) || ' ' || bool_or(((row)::due_work).undoing) FROM history`); n != "0 false" {
		t.Errorf("our outage counted: failures, undone = %s", n)
	}
}

// Every step of every route meets an outage that is over before the runner can ask. The steps are read from the lists, so one
// added later whose builder went round our clients turns this red.
func TestEveryStepInAnOutageThatIsOverAtOnce(t *testing.T) {
	r := newRig(t)
	r.pretend.blips, r.pretend.forgets = true, os.Getenv("FORGETS")
	ends := map[string]string{"create": "READY", "delete": "GONE", "pause": "PAUSED", "resume": "READY", "restore": "READY"}
	for name := range ends {
		if name != "create" {
			r.ready(name)
		}
		r.mustClick(name, name, "o-"+name)
	}
	r.must(`DELETE FROM world WHERE project = 'resume' AND thing IN ('database', 'port')`)
	defer run(r.server("a", r.runner(r.store), noWitness{}))()
	for name, end := range ends {
		until(t, name+" ends", func() bool {
			r.must(`UPDATE due_work SET due_at = clock_timestamp() WHERE lease_owner IS NULL AND due_at > clock_timestamp()`)
			return r.status(name) == end
		})
	}
	if n := r.ask(`SELECT max(((row)::due_work).failures) || ' ' || bool_or(((row)::due_work).undoing) FROM history`); n != "0 false" {
		t.Errorf("our outage counted: failures, undone = %s", n)
	}
}

// Our database is away twice, each time longer than the lease, while a step runs. The server lives: no death is counted
// (two would make the job one that waits and then goes alone), no failure, and it is not taken back.
func TestAnOutageOfOurDatabaseIsNoDeath(t *testing.T) {
	r := newRig(t)
	var ran atomic.Int32
	goOn := make(chan struct{})
	steps := []duework.Step{{Name: "long", Do: func(ctx context.Context, _ *job) error {
		ran.Add(1)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-goOn:
			return nil
		}
	}}, {Name: "end"}}
	ended := func(ctx context.Context, tx *sql.Tx, j *job, undone bool) error {
		return setStatus(ctx, tx, j.ProjectID, fmt.Sprint("undone=", undone), "")
	}
	r.put("p", "o", "restore", nil, "long", "end")
	runner := r.own(map[string]duework.Route{"restore": {Name: "restore", Tries: 3, Steps: steps, Ended: ended}})
	defer run(r.serverWith("a", shortLease, runner, noWitness{}))()
	for round := range int32(2) {
		until(t, "the step runs", func() bool { return ran.Load() > round })
		r.databaseAway(shortLease + 2*time.Second)
	}
	until(t, "the step runs again", func() bool { return ran.Load() > 2 })
	close(goOn)
	r.wait("p", "undone=false")
	if worst := r.ask(`SELECT max(((row)::due_work).attempts) || ' ' || max(((row)::due_work).failures) FROM history`); worst != "1 0" {
		t.Errorf("attempts, failures = %s", worst)
	}
}

func TestThePlatformDatabaseGoesAwayInMidStep(t *testing.T) {
	r := newRig(t)
	r.mustClick("create", "p", "o")
	r.mustClick("create", "neighbour", "another")
	for _, s := range []string{"a", "b"} {
		start(t, r.dsn, s, "SLOW=500ms", "LEASE="+shortLease.String())
	}
	until(t, "the disk is being made", func() bool { return r.ask(`SELECT count(*) FROM calls WHERE step = 'disk'`) != "0" })
	r.databaseAway(shortLease + time.Second)
	for _, p := range []string{"p", "neighbour"} {
		r.wait(p, "READY")
		r.want(p, readyThings)
	}
}

// What the step waits for never comes (an image that is not there, a broken backup): that has an end. A machine that is
// away is no such wait: it may last for days.
func TestWaitingHasAnEndButNotForAMachine(t *testing.T) {
	r := newRig(t)
	var looked atomic.Int32
	step := duework.Step{Name: "database", Looks: 5, Do: func(_ context.Context, j *job) error {
		if j.ProjectID == "never" {
			return duework.Later(10*time.Millisecond, "starting")
		}
		if looked.Add(1) < 40 {
			return duework.Away(10*time.Millisecond, "the machine is away")
		}
		return nil
	}}
	ended := func(ctx context.Context, tx *sql.Tx, j *job, undone bool) error {
		return setStatus(ctx, tx, j.ProjectID, map[bool]string{true: "FAILED", false: "READY"}[undone], "")
	}
	r.put("never", "o", "create", nil, "database")
	r.put("machine", "o2", "create", nil, "database")
	defer run(r.server("a", r.own(map[string]duework.Route{"create": {Name: "create", Tries: 3, Steps: []duework.Step{step}, Ended: ended}}), noWitness{}))()
	r.wait("never", "FAILED")
	r.wait("machine", "READY")
}

func TestNoSecretAndNothingHugeIsSavedWithAJob(t *testing.T) {
	r := newRig(t)
	for name, data := range map[string]map[string]string{"named": {"ownerPassword": "hunter2"}, "huge": {"disk": strings.Repeat("x", 1<<20)}} {
		r.put(name, name, "create", nil, "names", "vault")
		runner := r.own(map[string]duework.Route{"create": {Name: "create", Tries: 1, Steps: []duework.Step{{Name: "names", Do: func(_ context.Context, j *job) error { j.Data = data; return nil }}, {Name: "vault"}},
			Ended: func(ctx context.Context, tx *sql.Tx, j *job, undone bool) error {
				return setStatus(ctx, tx, j.ProjectID, fmt.Sprintf("undone=%v", undone), "")
			}}})
		stop := run(r.server(name, runner, noWitness{}))
		r.wait(name, "undone=true")
		stop()
	}
	if n := r.ask(`SELECT count(*) FROM history WHERE row LIKE '%hunter2%' OR length(row) > 5000`); n != "0" {
		t.Errorf("%s saved rows hold a password or a huge value", n)
	}
	for _, bad := range []storage.RouteJob{{OrgID: "o", Route: "create", Steps: []string{"x"}}, {ProjectID: "p", OrgID: "o", Route: "create"}} {
		if err := r.tx(func(tx *sql.Tx) error { _, err := postgres.StartRouteTx(context.Background(), tx, bad); return err }); err == nil {
			t.Errorf("an empty job was saved: %+v", bad)
		}
	}
}

func TestAFullDiskLosesNothing(t *testing.T) {
	r := newRig(t)
	// a sequence keeps its count when the statement is refused
	r.must(`CREATE SEQUENCE refused; CREATE FUNCTION full_disk() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN PERFORM nextval('refused'); RAISE EXCEPTION 'no space left' USING ERRCODE = '53100'; END $$`)
	full, room := `CREATE TRIGGER full_disk BEFORE INSERT OR UPDATE OR DELETE ON due_work FOR EACH ROW EXECUTE FUNCTION full_disk()`, `DROP TRIGGER full_disk ON due_work`
	r.must(full)
	if err := r.click("create", "p", "o"); err == nil || r.status("p") != "" {
		t.Errorf("click on a full disk: %v, status %q", err, r.status("p"))
	}
	r.must(room)
	r.mustClick("create", "p", "o")
	start(t, r.dsn, "a", "SLOW=300ms")
	until(t, "the disk is being made", func() bool { return r.ask(`SELECT count(*) FROM calls WHERE step = 'disk'`) != "0" })
	r.must(full)
	until(t, "the server was refused again and again", func() bool { return r.ask(`SELECT last_value >= 4 FROM refused`) == "true" })
	r.must(room)
	r.wait("p", "READY")
	r.want("p", readyThings)
}

func TestASuspendedAccount(t *testing.T) {
	r := newRig(t)
	r.ready("del")
	r.must(`INSERT INTO stopped VALUES ('bad')`)
	r.mustClick("create", "p", "bad")
	r.mustClick("delete", "del", "bad")
	start(t, r.dsn, "a")
	r.wait("del", "GONE")
	until(t, "the create sleeps", func() bool { return strings.Contains(r.row("p"), "suspended") })
	if n := r.ask(`SELECT count(*) FROM calls WHERE project = 'p'`); n != "0" {
		t.Errorf("a suspended account's create ran %s steps: %s", n, r.row("p"))
	}
	r.must(`DELETE FROM stopped`)
	r.must(`UPDATE due_work SET due_at = now() WHERE org_id = 'bad' AND lease_owner IS NULL`) // what the release does
	r.wait("p", "READY")
}

// What a step says on an error is not always a text that Postgres takes. The failure is counted all the same, the row is given
// back, and no login stands in it.
func TestAnyErrorOfAStepIsSavedWithItsJob(t *testing.T) {
	r := newRig(t)
	said := errors.New("disk caf\xc3 \x00 postgres://app:hidden@db/x " + strings.Repeat("é", 5000))
	routes := map[string]duework.Route{"delete": {Name: "delete", Steps: []duework.Step{{Name: "a", Do: func(context.Context, *job) error { return said }}}}}
	r.put("p", "o", "delete", nil, "a")
	defer run(r.server("a", r.own(routes), noWitness{}))()
	until(t, "the failure is counted and the row given back", func() bool {
		return r.ask(`SELECT count(*) FROM due_work WHERE failures = 1 AND lease_owner IS NULL`) == "1"
	})
	if note := r.ask(`SELECT last_error FROM due_work`); !strings.HasPrefix(note, "disk caf") || strings.Contains(note, "hidden") || len(note) > 600 {
		t.Errorf("the note is %q", note)
	}
}

func TestAPanicIsTheStepsFailure(t *testing.T) {
	r := newRig(t)
	r.mustClick("create", "p", "o")
	start(t, r.dsn, "a", "FAIL=vault:1:panic")
	r.wait("p", "READY")
	r.want("p", readyThings)
	if n := r.ask(`SELECT max(((row)::due_work).failures) FROM history`); n != "1" {
		t.Errorf("the panic counted as %s failures", n)
	}
}

// What the end of a route writes is refused by our own table: that is a failure and is tried again, not a lost job.
func TestAnEndThatCannotBeWrittenIsTriedAgain(t *testing.T) {
	r := newRig(t)
	r.must(`CREATE TABLE ends (p TEXT PRIMARY KEY); INSERT INTO ends VALUES ('p')`)
	ended := func(ctx context.Context, tx *sql.Tx, j *job, _ bool) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO ends VALUES ($1)`, j.ProjectID)
		return err
	}
	r.put("p", "o", "pause", nil, "s")
	routes := map[string]duework.Route{"pause": {Name: "pause", Steps: []duework.Step{{Name: "s"}}, Ended: ended}}
	defer run(r.server("a", r.own(routes), noWitness{}))()
	until(t, "the failure is noted", func() bool { return strings.Contains(r.row("p"), "failures=1") })
	r.must(`DELETE FROM ends`)
	r.must(`UPDATE due_work SET due_at = clock_timestamp() WHERE lease_owner IS NULL`)
	r.gone("p")
	if r.ask(`SELECT count(*) FROM ends`) != "1" {
		t.Error("the end was not written")
	}
}

// The step that removes the project's rows must not remove the job with them: what comes after it would never be done.
func TestAStepThatRemovesItsOwnJobFails(t *testing.T) {
	r := newRig(t)
	var after atomic.Bool
	rows := duework.Step{Name: "rows", Save: func(ctx context.Context, tx *sql.Tx, j *job) error {
		_, err := tx.ExecContext(ctx, `DELETE FROM due_work WHERE project_id = $1`, j.ProjectID)
		return err
	}}
	last := duework.Step{Name: "last", Do: func(context.Context, *job) error { after.Store(true); return nil }}
	r.put("p", "o", "delete", nil, "rows", "last")
	defer run(r.server("a", r.own(map[string]duework.Route{"delete": {Name: "delete", Steps: []duework.Step{rows, last}}}), noWitness{}))()
	until(t, "a failure is noted", func() bool { return r.ask(`SELECT failures > 0 FROM due_work WHERE project_id = 'p'`) == "true" })
	if after.Load() {
		t.Error("the next step ran")
	}
}
