//go:build integration

package duework_test

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/duework"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/storage/postgres"
)

// overlaps counts steps of one project that ran at the same time.
func (r *rig) overlaps() string {
	return r.ask(`SELECT count(*) FROM calls a JOIN calls b ON a.project = b.project AND a.id < b.id
		WHERE b.at < COALESCE(a.ended, 'infinity')`)
}

func TestTwoServersNeverTakeTheSameRow(t *testing.T) {
	r := newRig(t)
	for i := range 40 {
		r.mustClick("create", fmt.Sprint("p", i), fmt.Sprint("o", i))
	}
	for _, s := range []string{"a", "b", "c"} {
		start(t, r.dsn, s, "SLOW=20ms")
	}
	for i := range 40 {
		r.wait(fmt.Sprint("p", i), "READY")
	}
	if n, o := r.ask(`SELECT count(*) FROM calls`), r.overlaps(); n != "200" || o != "0" {
		t.Errorf("%s step runs for 40 jobs of 5 steps, %s at the same time", n, o)
	}
	if r.ask(`SELECT count(DISTINCT server) FROM calls`) == "1" {
		t.Error("one server did everything")
	}
}

// A server stands still for longer than its lease, another finishes, then it wakes up. Without the project's lock.
func TestAFrozenServerWakesUpLate(t *testing.T) {
	r := newRig(t)
	r.mustClick("create", "p", "o")
	lease := "LEASE=" + shortLease.String()
	a := start(t, r.dsn, "a", "SLOW=1500ms", "SLOWSTEP=disk", "NOLOCK=1", lease)
	until(t, "the server is at the disk", func() bool { return r.ask(`SELECT count(*) FROM calls WHERE step = 'disk'`) == "1" })
	a.signal(syscall.SIGSTOP)
	start(t, r.dsn, "b", "NOLOCK=1", lease)
	r.wait("p", "READY")
	a.signal(syscall.SIGCONT)
	until(t, "the late server finds that the job is not its own", func() bool {
		return a.said("another server has the job") || a.said("lost its lease mid-run")
	})
	r.looked()
	if r.status("p") != "READY" {
		t.Errorf("the late server changed it to %s", r.status("p"))
	}
	r.want("p", readyThings)
	if n := r.ask(`SELECT count(*) FROM calls WHERE server = 'a' AND project = 'p' AND at > (SELECT min(at) FROM calls WHERE server = 'b')`); n != "0" {
		t.Errorf("the late server began %s more steps", n)
	}
}

// A message brings the servers to the table at once; a doubled one does no harm, and without any the table is looked at all the same.
func TestAMessageWakesTheServers(t *testing.T) {
	r := newRig(t)
	a := duework.NewRouteDispatcher(duework.Config{Owner: "a", Lease: longLease, Concurrency: 8, Limit: 8}, r.runner(r.store), storage.RouteClaim{PerOrg: 5}, noWitness{})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { a.Run(ctx, time.Hour); close(done) }()
	r.mustClick("create", "rung", "o")
	a.Wake("rung")
	r.wait("rung", "READY")
	r.mustClick("create", "twice", "o")
	for range 500 {
		a.Wake("twice")
	}
	r.wait("twice", "READY")
	if n := r.ask(`SELECT count(*) FROM calls WHERE project = 'twice'`); n != "5" {
		t.Errorf("500 messages: %s step runs, want 5", n)
	}
	a.Wake("nobody knows it")
	cancel()
	<-done
	defer run(r.server("b", r.runner(r.store), noWitness{}))()
	r.mustClick("create", "lost", "o")
	r.wait("lost", "READY")
}

// The message reaches every server, and the one that holds the project stops its step at once: here the lease would be looked
// at only after a quarter of an hour, and the step has no end of its own.
func TestTheHolderStopsAtTheMessage(t *testing.T) {
	r := newRig(t)
	began, stopped := make(chan struct{}), make(chan struct{})
	endless := duework.Step{Name: "work", Do: func(ctx context.Context, _ *job) error {
		close(began)
		<-ctx.Done()
		close(stopped)
		return ctx.Err()
	}}
	routes := map[string]duework.Route{"create": {Name: "create", Steps: []duework.Step{endless}}, "delete": {Name: "delete", Steps: []duework.Step{{Name: "remove"}}}}
	a, b := r.serverWith("a", time.Hour, r.own(routes), noWitness{}), r.serverWith("b", time.Hour, r.own(routes), noWitness{})
	r.put("p", "o", "create", nil, "work")
	defer run(a)()
	<-began
	defer run(b)()
	if err := r.order("delete", "p", "o", nil, []string{"remove"}, "*"); err != nil {
		t.Fatal(err)
	}
	a.Wake("p")
	b.Wake("p")
	select {
	case <-stopped:
	case <-time.After(stepsEnd):
		t.Fatal("the holder did not stop its step at the message")
	}
	r.gone("p")
}

// stepsEnd is well under the 20 s after which a step is ended in any case.
const stepsEnd = 15 * time.Second

func TestAnOldAndANewServerSideBySide(t *testing.T) {
	r := newRig(t)
	ctx, now := context.Background(), time.Now()
	r.mustClick("create", "p", "o")
	if err := r.store.NotifyDueWork(ctx, storage.DueBackup, "p", now, now); err != nil {
		t.Fatal(err)
	}
	rows, err := r.store.ClaimDueWork(ctx, "old", now.Add(time.Hour), time.Minute, 50, []string{storage.DueFunctionTasks, storage.DueFunctionCron, storage.DueBackup})
	if err != nil || len(rows) != 1 || rows[0].Kind != storage.DueBackup {
		t.Fatalf("the old server took %v, %v", rows, err)
	}
	// A newer server planned a step this one does not know: it must leave the job alone.
	r.put("newer", "o", "delete", nil, append([]string{"queues"}, r.routes()["delete"].Names()...)...)
	// An older server planned and did the first steps of a route that has one more in front by now.
	r.ready("older")
	r.put("older", "o", "delete", nil, "database", "copy", "disk", "vault")
	r.must(`UPDATE due_work SET done = '{database}' WHERE project_id = 'older'`)
	r.must(`DELETE FROM world WHERE project = 'older' AND thing = 'database'`)
	start(t, r.dsn, "a")
	r.wait("older", "GONE")
	r.want("older", "")
	r.looked()
	if row := r.row("newer"); !strings.HasPrefix(row, "delete done= ") {
		t.Errorf("a server without the step took the job: %q", row)
	}
}

// An update: a job begun by the older version, the newer one does its new step "bucket" and is stopped; the older one goes
// on. It may not take back or end a job that holds a step it does not know.
func TestAnOlderServerDoesNotEndAJobWithAStepItDoesNotKnow(t *testing.T) {
	for _, how := range []string{"undone", "finished"} {
		t.Run(how, func(t *testing.T) {
			r := newRig(t)
			r.must(`INSERT INTO status VALUES ('p', 'ASKED')`)
			ended := func(ctx context.Context, tx *sql.Tx, j *job, undone bool) error {
				return setStatus(ctx, tx, j.ProjectID, map[bool]string{true: "FAILED", false: "READY"}[undone], "")
			}
			database := func(answer error) duework.Step {
				return duework.Step{Name: "database", Do: func(context.Context, *job) error { return answer }}
			}
			names := duework.Step{Name: "names"}
			newer := r.own(map[string]duework.Route{"create": {Name: "create", Tries: 3, Ended: ended, Steps: []duework.Step{names, r.plain("bucket", "bucket"), database(duework.Away(50*time.Millisecond, "starting"))}}})
			var says error
			if how == "undone" {
				says = duework.ErrRefused
			}
			older := r.own(map[string]duework.Route{"create": {Name: "create", Tries: 3, Ended: ended, Steps: []duework.Step{names, database(says)}}})
			r.put("p", "o", "create", nil, "names", "database")
			stop := run(r.server("new", newer, noWitness{}))
			until(t, "the new step is done", func() bool { return strings.Contains(r.row("p"), "bucket") })
			stop()
			before := r.row("p")
			stop = run(r.server("old", older, noWitness{}))
			r.looked()
			stop()
			if after := r.row("p"); after != before || r.status("p") != "ASKED" || r.things("p") == "" {
				t.Errorf("the older server touched it: %s, row %q, was %q, left: %s", r.status("p"), after, before, r.things("p"))
			}
			defer run(r.server("new again", newer, noWitness{}))()
			newer.Routes["create"].Steps[2].Do = nil
			r.wait("p", "READY")
		})
	}
}

// The version before knows neither the route nor, one update earlier, the kind. The row stays as it is.
func TestGoingBackAVersionLeavesUnknownWorkAlone(t *testing.T) {
	r := newRig(t)
	r.put("p", "o", "archive", nil, "pack", "ship")
	before := r.ask(`SELECT due_work::text FROM due_work WHERE project_id = 'p'`)
	start(t, r.dsn, "older")
	r.looked()
	rows, err := r.store.ClaimDueWork(context.Background(), "oldest", time.Now().Add(time.Hour), time.Minute, 50, []string{storage.DueFunctionTasks, storage.DueFunctionCron, storage.DueBackup})
	if err != nil || len(rows) != 0 {
		t.Fatal(rows, err)
	}
	if after := r.ask(`SELECT due_work::text FROM due_work WHERE project_id = 'p'`); after != before {
		t.Errorf("the row changed: %s, was %s", after, before)
	}
}

// A kind that is still on the old way holds the project's lease of today; the queue waits, and the other way round.
func TestTheOldWayAndTheQueueShareOneLease(t *testing.T) {
	r := newRig(t)
	claimer := func() service.ProjectOperationClaimer {
		db, err := sql.Open("postgres", r.dsn)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Close() })
		return service.NewAdvisoryOperationClaimer(postgres.NewLeaderSession(db).Lock)
	}
	oldServer, newServer := claimer(), claimer()
	runner := r.runner(r.store)
	runner.Lock = func(ctx context.Context, project string) (func(), func(context.Context) bool, bool, error) {
		release, got, err := newServer.Claim(ctx, project, "route")
		return release, always, err == nil && !got, err
	}
	inside, goOn := make(chan string, 8), make(chan struct{})
	runner.Routes = map[string]duework.Route{"probe": probe, "delete": {Name: "delete", Steps: []duework.Step{{Name: "remove", Do: func(_ context.Context, j *job) error {
		inside <- j.ProjectID
		<-goOn
		return nil
	}}}}}
	defer run(r.server("new", runner, noWitness{}))()
	for _, op := range []service.ProjectOperation{service.OperationMajorUpgrade, service.OperationTierChange, service.OperationCopies, service.OperationUpgrade} {
		p := strings.ReplaceAll(string(op), " ", "")
		release, got, err := oldServer.Claim(context.Background(), p, op)
		if err != nil || !got {
			t.Fatal(got, err)
		}
		r.put(p, p, "delete", nil, "remove")
		until(t, "the queue has met the old way", func() bool { return strings.Contains(r.row(p), "another change of this project") })
		r.looked()
		if len(inside) != 0 || r.ask(`SELECT failures FROM due_work WHERE project_id = $1`, p) != "0" {
			t.Errorf("%s: the queue began beside the old way, or waiting counted as a failure: %s", op, r.row(p))
		}
		release()
		<-inside
		if _, got, err := oldServer.Claim(context.Background(), p, op); got || err != nil {
			t.Errorf("%s: the old way began beside the queue, %v", op, err)
		}
		goOn <- struct{}{}
		r.gone(p)
	}
}

// One job kills every server that runs it. The jobs beside it end well and are not taken back; the bad one rests longer
// each time, is never counted as failed or done, and ends when the fault is repaired.
func TestAJobThatKillsEveryServer(t *testing.T) {
	r := newRig(t)
	r.mustClick("create", "p", "o")
	for i := range 4 {
		r.mustClick("create", fmt.Sprint("other", i), "o2")
	}
	stop, fixed := make(chan struct{}), make(chan struct{})
	var servers sync.WaitGroup
	defer func() { close(stop); servers.Wait() }()
	for _, s := range []string{"a", "b"} {
		servers.Add(1)
		go func() {
			defer servers.Done()
			for !isClosed(stop) {
				startedAgain(r, s, fixed, stop)
			}
		}()
	}
	for i := range 4 {
		r.wait(fmt.Sprint("other", i), "READY")
	}
	until(t, "four servers died of it", func() bool { n, _ := strconv.Atoi(r.ask(`SELECT count(*) FROM killed`)); return n >= 4 })
	if row := r.row("p"); !strings.Contains(row, "failures=0") || !strings.Contains(row, "undoing=false") {
		t.Errorf("the bad job: %q, %s", row, r.status("p"))
	}
	close(fixed)
	r.must(`UPDATE killed SET what = 'repaired'`)
	r.wait("p", "READY")
}

func isClosed(c chan struct{}) bool {
	select {
	case <-c:
		return true
	default:
		return false
	}
}

// startedAgain runs one server until it dies or stop says so; until fixed the job kills it. The caller starts it again, as
// the cluster does.
func startedAgain(r *rig, name string, fixed, stop chan struct{}) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		select {
		case <-stop:
			cancel()
		case <-ctx.Done():
		}
	}()
	cmd := exec.CommandContext(ctx, os.Args[0])
	cmd.Env = append(os.Environ(), "SERVER="+name, "DSN="+r.dsn, "SLOW=100ms", "POLL=50ms", "LEASE="+shortLease.String())
	if !isClosed(fixed) {
		cmd.Env = append(cmd.Env, "KILL=database:half:99", "KILLPROJECT=p")
	}
	_ = cmd.Run() // it is killed, one way or the other
}

func TestFourCleanStopsAreNotFailures(t *testing.T) {
	r := newRig(t)
	r.ready("p")
	r.mustClick("restore", "p", "o")
	for i := range 4 {
		name := fmt.Sprint("s", i)
		s := start(t, r.dsn, name, "SLOW=10m")
		until(t, "the server is at a step", func() bool { return r.ask(`SELECT count(*) FROM calls WHERE server = $1`, name) != "0" })
		s.signal(syscall.SIGTERM)
		until(t, "the job is given back", func() bool { return r.ask(`SELECT count(*) FROM due_work WHERE lease_owner IS NULL`) == "1" })
	}
	if row := r.row("p"); !strings.Contains(row, "failures=0") || !strings.Contains(row, "undoing=false") {
		t.Errorf("four updates count as failures: %s", row)
	}
	start(t, r.dsn, "last")
	r.wait("p", "READY")
}

// One server loses a row, takes it again itself, and the first run ends late: it must not remove the second run's row.
func TestTheSameServerHoldsARowASecondTime(t *testing.T) {
	r := newRig(t)
	r.mustClick("create", "p", "o")
	take := func(name string) storage.RouteJob {
		jobs, err := r.store.ClaimRoutes(context.Background(), storage.RouteClaim{Owner: name, Lease: longLease, Limit: 1, PerOrg: 1, Known: r.runner(r.store).Known()})
		if err != nil || len(jobs) != 1 {
			t.Fatalf("%v %v", jobs, err)
		}
		return jobs[0]
	}
	first := take("a#1")
	r.must(`UPDATE due_work SET lease_expires_at = clock_timestamp() - interval '1 second'`)
	take("a#2")
	if ok, err := r.store.EndRoute(context.Background(), first, nil); ok || err != nil {
		t.Errorf("the late first run removed the row of the second: %v, %v", ok, err)
	}
}

// When a job is due and how long a claim holds is the database's clock; a server a year ahead or behind changes nothing.
func TestAServersWrongClockChangesNothing(t *testing.T) {
	r := newRig(t)
	for i, off := range []time.Duration{365 * 24 * time.Hour, -365 * 24 * time.Hour} {
		p := fmt.Sprint("p", i)
		r.mustClick("create", p, p)
		r.must(`UPDATE due_work SET due_at = clock_timestamp() + interval '1 hour' WHERE project_id = $1`, p)
		cfg := duework.Config{Owner: p, Lease: longLease, Concurrency: 2, Limit: 2, Now: func() time.Time { return time.Now().Add(off) }}
		stop := run(duework.NewRouteDispatcher(cfg, r.runner(r.store), storage.RouteClaim{PerOrg: 5}, noWitness{}))
		r.looked()
		if n := r.ask(`SELECT count(*) FROM calls WHERE project = $1`, p); n != "0" {
			t.Errorf("clock %v: %s steps before it was due", off, n)
		}
		r.must(`UPDATE due_work SET due_at = clock_timestamp() WHERE project_id = $1`, p)
		r.wait(p, "READY")
		stop()
	}
}

// A server stands still inside a transaction of the queue. The database ends that transaction, so neither the other
// servers' claims nor the customer's next click wait for it.
func TestAServerFrozenInsideATransaction(t *testing.T) {
	for how, when := range map[string]string{"claim": "NEW.lease_owner LIKE 'a#%' AND OLD.lease_owner IS NULL", "save": "NEW.lease_owner LIKE 'a#%' AND NEW.done <> OLD.done"} {
		t.Run(how, func(t *testing.T) {
			r := newRig(t)
			r.ready("p")
			r.must(`CREATE FUNCTION slowly() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN PERFORM pg_sleep(2); RETURN NEW; END $$`)
			r.must(`CREATE TRIGGER slowly BEFORE UPDATE ON due_work FOR EACH ROW WHEN (` + when + `) EXECUTE FUNCTION slowly()`)
			r.mustClick("pause", "p", "o")
			lease := "LEASE=" + shortLease.String()
			a := start(t, r.dsn, "a", lease)
			until(t, "the server is inside", func() bool {
				return r.ask(`SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND wait_event = 'PgSleep'`) == "1"
			})
			a.signal(syscall.SIGSTOP)
			start(t, r.dsn, "b", lease)
			clicked := make(chan error, 1)
			go func() { clicked <- r.click("delete", "p", "o") }()
			r.mustClick("create", "healthy", "well")
			r.wait("healthy", "READY")
			select {
			case err := <-clicked:
				if err != nil {
					t.Error(err)
				}
			case <-time.After(patience):
				t.Error("the customer's own delete still waits for the frozen server")
			}
			// The project's own lease is a session of that server: it ends with the process, which the cluster's check of the
			// server's health restarts. Its number and the row's lease name keep out what it does before.
			a.signal(syscall.SIGKILL)
			r.wait("p", "GONE")
		})
	}
}

// losing is a way to the database that lets the next statement with what in it reach the server and loses the answer.
func losing(t *testing.T, dsn, what string) (string, *atomic.Bool, *atomic.Int64) {
	t.Helper()
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	server := u.Host
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	armed, lost := &atomic.Bool{}, &atomic.Int64{}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			s, err := net.Dial("tcp", server)
			if err != nil {
				_ = c.Close()
				continue
			}
			mute := &atomic.Bool{}
			go passOn(c, s, what, armed, mute)
			go answers(s, c, mute, lost)
		}
	}()
	u.Host = ln.Addr().String()
	return u.String(), armed, lost
}

func passOn(c, s net.Conn, what string, armed, mute *atomic.Bool) {
	parsed := false
	b := make([]byte, 1<<20)
	for {
		n, err := c.Read(b)
		if n > 0 {
			hit := bytes.Contains(b[:n], []byte(what))
			if (b[0] == 'Q' && hit || b[0] == 'B' && parsed) && armed.CompareAndSwap(true, false) {
				mute.Store(true)
			}
			parsed = b[0] == 'P' && hit
			_, _ = s.Write(b[:n])
		}
		if err != nil {
			_ = s.Close()
			return
		}
	}
}

func answers(s, c net.Conn, mute *atomic.Bool, lost *atomic.Int64) {
	b := make([]byte, 1<<16)
	for {
		n, err := s.Read(b)
		if n > 0 && mute.Load() {
			lost.Add(1)
			_ = c.Close()
			_ = s.Close()
			return
		}
		if n > 0 {
			_, _ = c.Write(b[:n])
		}
		if err != nil {
			_ = c.Close()
			return
		}
	}
}

// The claim is saved, its answer is lost. The rows come back at once, no second batch is held, nothing counts as a death.
func TestAClaimWhoseAnswerIsLost(t *testing.T) {
	r := newRig(t)
	for i := range 9 {
		r.mustClick("create", fmt.Sprint("p", i), fmt.Sprint("o", i))
	}
	dsn, armed, lost := losing(t, r.dsn, "COMMIT")
	store, err := postgres.NewWithMaxConns(dsn, 6)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	d := duework.NewRouteDispatcher(duework.Config{Owner: "a", Lease: longLease, Concurrency: 3, Limit: 3}, r.runner(store), storage.RouteClaim{PerOrg: 5}, noWitness{})
	armed.Store(true)
	d.Tick(context.Background())
	if lost.Load() != 1 {
		t.Fatalf("%d answers were lost", lost.Load())
	}
	if n := r.ask(`SELECT count(*) FROM due_work WHERE lease_owner IS NOT NULL OR attempts > 0`); n != "0" {
		t.Errorf("after the lost answer %s jobs are held or count a death", n)
	}
	defer run(d)()
	for i := range 9 {
		r.wait(fmt.Sprint("p", i), "READY")
	}
	if n := r.ask(`SELECT count(*) FROM calls`); n != "45" {
		t.Errorf("%s step runs for 9 jobs of 5 steps", n)
	}
}

// The project's lease is a session of our database. When it ends, the next step does not begin without a new one.
func TestNoStepBeginsWithoutTheProjectsLease(t *testing.T) {
	r := newRig(t)
	var held atomic.Bool
	var claims, bare atomic.Int32
	step := func(name string, lose bool) duework.Step {
		return duework.Step{Name: name, Do: func(context.Context, *job) error {
			if !held.Load() {
				bare.Add(1)
			}
			if lose {
				held.Store(false)
			}
			return nil
		}}
	}
	runner := r.own(map[string]duework.Route{"pause": {Name: "pause", Steps: []duework.Step{step("a", true), step("b", false)}}})
	runner.Lock = func(context.Context, string) (func(), func(context.Context) bool, bool, error) {
		claims.Add(1)
		held.Store(true)
		return func() {}, func(context.Context) bool { return held.Load() }, false, nil
	}
	r.put("p", "o", "pause", nil, "a", "b")
	stop := run(r.server("a", runner, noWitness{}))
	r.gone("p")
	stop()
	if bare.Load() != 0 || claims.Load() != 2 {
		t.Errorf("%d steps without the lease, %d claims", bare.Load(), claims.Load())
	}
}

var errGone = errors.New("the project is gone")
