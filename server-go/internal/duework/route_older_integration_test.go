//go:build integration

package duework_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/lib/pq"

	"github.com/excalibase/provisioning-poc/internal/duework"
	"github.com/excalibase/provisioning-poc/internal/imagepull"
	"github.com/excalibase/provisioning-poc/internal/storage/postgres"
	"github.com/excalibase/provisioning-poc/internal/testutil/pgstore"
	"github.com/excalibase/provisioning-poc/internal/testutil/testimages"
)

func (r *rig) stopped() bool {
	return r.ask(`SELECT count(*) FROM route_noted WHERE stopped_at IS NOT NULL`) == "1"
}

func (r *rig) accept(note duework.Witness) {
	r.t.Helper()
	if err := (&duework.Gate{Store: r.store, Witness: note}).Accept(context.Background()); err != nil {
		r.t.Fatal(err)
	}
}

// copied makes a second database as this one is now, as a backup of it would be.
func (r *rig) copied() *rig {
	r.t.Helper()
	admin, source := r.admin()
	name := "older_" + source
	until(r.t, "the copy is made", func() bool {
		_, _ = admin.Exec(`SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname = $1`, source)
		_, err := admin.Exec(fmt.Sprintf(`CREATE DATABASE %s TEMPLATE %s`, pq.QuoteIdentifier(name), pq.QuoteIdentifier(source)))
		return err == nil
	})
	until(r.t, "our connections are new again", func() bool { return r.ask(`SELECT 1`) == "1" && r.store.DB().Ping() == nil })
	dsn := strings.Replace(r.dsn, "/"+source, "/"+name, 1)
	w, store := openWorld(dsn, "test")
	r.t.Cleanup(func() {
		_, _ = w.db.Close(), store.Close()
		_, _ = admin.Exec(fmt.Sprintf(`DROP DATABASE IF EXISTS %s WITH (FORCE)`, pq.QuoteIdentifier(name)))
	})
	return &rig{world: w, t: r.t, store: store, dsn: dsn}
}

// Our own database comes back from a backup with a delete that the customer has taken back since.
func TestARestoredPlatformDatabaseStopsTheQueue(t *testing.T) {
	r := newRig(t)
	note := filepath.Join(t.TempDir(), "seen")
	r.ready("p")
	r.ready("q")
	r.mustClick("delete", "p", "o")
	old := r.copied()
	// the customer takes it back; another job runs; its number is noted outside
	if err := r.tx(func(tx *sql.Tx) error {
		ok, err := postgres.TakeBackRouteTx(context.Background(), tx, "p", "delete", "database")
		if err == nil && !ok {
			return errors.New("not taken back")
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	first := start(t, r.dsn, "a", "WITNESS="+note)
	r.mustClick("pause", "q", "o")
	r.wait("q", "PAUSED")
	first.signal(syscall.SIGTERM)

	// a real restore replays the log, in which a sequence is 32 numbers ahead
	old.must(`SELECT setval('route_number', last_value + 32) FROM route_number`)
	start(t, old.dsn, "b", "WITNESS="+note)
	start(t, old.dsn, "c", "WITNESS="+note)
	until(t, "the stop is noticed", old.stopped)
	old.looked()
	if n := old.ask(`SELECT count(*) FROM calls`); n != "0" || old.status("p") == "GONE" {
		t.Fatalf("%s steps ran on the restored database, p is %s", n, old.status("p"))
	}
	gate := duework.Gate{Store: old.store, Witness: fileWitness(note)}
	if err := gate.Open(context.Background()); !errors.Is(err, duework.ErrDatabaseIsOlder) {
		t.Fatalf("the gate says %v", err)
	}
	// staff look, drop the delete, let the queue go on
	old.ready("r")
	old.mustClick("delete", "r", "o")
	old.must(`DELETE FROM due_work WHERE project_id = 'p'`)
	old.accept(fileWitness(note))
	old.wait("r", "GONE")
	old.want("p", standing)
}

// Our database comes back from a backup and the note outside is gone too (its namespace made anew, the file lost with the disk).
func TestARestoredDatabaseWithoutTheNoteOutside(t *testing.T) {
	r := newRig(t)
	note := filepath.Join(t.TempDir(), "seen")
	r.ready("q")
	r.ready("p")
	a := start(t, r.dsn, "a", "WITNESS="+note)
	r.mustClick("pause", "q", "o")
	r.wait("q", "PAUSED")
	a.signal(syscall.SIGKILL)
	until(t, "the note is lost", func() bool { _ = os.Remove(note); return !a.runs() })
	_ = os.Remove(note)
	r.mustClick("delete", "p", "o")
	start(t, r.dsn, "b", "WITNESS="+note)
	until(t, "the stop is noticed", r.stopped)
	r.looked()
	if r.status("p") == "GONE" || r.things("p") != standing {
		t.Errorf("the queue ran the old delete: %s, %s", r.status("p"), r.things("p"))
	}
}

// Three servers, a lot of work and a note outside: no false stop.
func TestTheNoteNeverStopsHealthyServers(t *testing.T) {
	r := newRig(t)
	note := filepath.Join(t.TempDir(), "seen")
	const jobs = 60
	for i := range jobs {
		r.mustClick("create", fmt.Sprint("p", i), fmt.Sprint("o", i))
	}
	var servers []*server
	for i := range 3 {
		servers = append(servers, start(t, r.dsn, fmt.Sprint("s", i), "WITNESS="+note, "POLL=20ms"))
	}
	for i := range jobs {
		r.wait(fmt.Sprint("p", i), "READY")
	}
	for i, s := range servers {
		if s.said("older than") {
			t.Errorf("server %d stopped", i)
		}
	}
}

// moody is a note outside that fails in a chosen way until it is healed.
type moody struct {
	fileWitness
	asked         atomic.Int32
	raise, silent atomic.Bool
}

func (m *moody) Seen(ctx context.Context) (int64, error) {
	m.asked.Add(1)
	if m.silent.Load() {
		<-ctx.Done()
		return 0, ctx.Err()
	}
	return m.fileWitness.Seen(ctx)
}

func (m *moody) Raise(ctx context.Context, n int64) error {
	m.asked.Add(1)
	if m.raise.Load() {
		return errors.New("forbidden")
	}
	return m.fileWitness.Raise(ctx, n)
}

// No right to the note, or a cluster that does not answer: no job runs, clicks are saved, and the queue goes on by itself
// afterwards. Above all the very first start may not leave a state that looks like a restored database.
func TestTheNoteOutsideIsForbiddenOrSilent(t *testing.T) {
	for how, looks := range map[string]int32{"forbidden": 6, "silent": 2} {
		t.Run(how, func(t *testing.T) {
			r := newRig(t)
			w := &moody{fileWitness: fileWitness(filepath.Join(t.TempDir(), "seen"))}
			w.raise.Store(how == "forbidden")
			w.silent.Store(how == "silent")
			r.mustClick("create", "p", "o")
			defer run(r.server("a", r.runner(r.store), w))()
			until(t, "the note was asked for again and again", func() bool { return w.asked.Load() >= looks })
			if n := r.ask(`SELECT count(*) FROM calls`); n != "0" {
				t.Errorf("%s steps ran without the note", n)
			}
			w.raise.Store(false)
			w.silent.Store(false)
			r.wait("p", "READY")
			// Lost later on: that is a stop. A look under way that has read the note already may write it once more.
			until(t, "the loss is noticed", func() bool { _ = os.Remove(string(w.fileWitness)); return r.stopped() })
			r.ready("q")
			r.mustClick("delete", "q", "o")
			r.looked()
			if n := r.ask(`SELECT count(*) FROM calls WHERE project = 'q'`); n != "0" {
				t.Errorf("the note was lost and %s steps ran", n)
			}
			r.accept(w)
			r.wait("q", "GONE")
		})
	}
}

// olderThan5000 is a database whose note outside says that more was done than it knows.
func (r *rig) olderThan5000() fileWitness {
	r.t.Helper()
	note := fileWitness(filepath.Join(r.t.TempDir(), "seen"))
	if err := note.Raise(context.Background(), 5000); err != nil {
		r.t.Fatal(err)
	}
	r.must(`UPDATE route_noted SET number = 4990`)
	return note
}

// The database lacks the last saves (a crash and a copy without them, or a backup). Until staff have looked: no row from
// before runs, no delete and no restore, no undo; a new click on create, resume and pause runs at once, with a number
// higher than any shown.
func TestWhatGoesOnWhileTheDatabaseIsOlder(t *testing.T) {
	r := newRig(t)
	for _, p := range []string{"old-pause", "new-pause", "new-delete", "new-restore", "new-resume"} {
		r.ready(p)
	}
	r.must(`DELETE FROM world WHERE project = 'new-resume' AND thing IN ('database', 'port')`)
	note := r.olderThan5000()
	r.mustClick("pause", "old-pause", "o1")
	r.mustClick("create", "old-create", "o1")
	defer run(r.server("a", r.runner(r.store), note), r.server("b", r.runner(r.store), note))()
	until(t, "the stop is noticed", r.stopped)
	for _, route := range []string{"create", "resume", "pause", "delete", "restore"} {
		r.mustClick(route, "new-"+route, "o2")
	}
	r.wait("new-create", "READY")
	r.wait("new-resume", "READY")
	r.wait("new-pause", "PAUSED")
	r.looked()
	if ran := r.ask(`SELECT string_agg(DISTINCT project, ' ') FROM calls WHERE project NOT IN ('new-create', 'new-resume', 'new-pause')`); ran != "" {
		t.Errorf("ran before staff looked: %s", ran)
	}
	if low := r.ask(`SELECT count(*) FROM history WHERE ((row)::due_work).lease_owner IS NOT NULL AND ((row)::due_work).number <= 5000`); low != "0" {
		t.Errorf("%s claims with a number shown before", low)
	}
	gate := duework.Gate{Store: r.store, Witness: note}
	if older, err := gate.Older(context.Background()); err != nil || !older {
		t.Errorf("older = %v, %v", older, err)
	}
	r.must(`DELETE FROM due_work WHERE project_id = 'old-create'`) // staff drop what is old
	r.accept(note)
	r.wait("new-delete", "GONE")
	r.wait("new-restore", "READY")
	r.wait("old-pause", "PAUSED")
}

// A create that fails while the database is older is not taken back before staff have looked: it may have been finished
// long ago and hold data.
func TestACreateIsNotTakenBackWhileTheDatabaseIsOlder(t *testing.T) {
	r := newRig(t)
	note := r.olderThan5000()
	r.fail = "open:99:error"
	defer run(r.server("a", r.runner(r.store), note))()
	until(t, "the stop is noticed", r.stopped)
	r.mustClick("create", "p", "o")
	until(t, "turned round", func() bool { return strings.Contains(r.row("p"), "undoing=true") })
	r.looked()
	if r.ask(`SELECT count(*)::text FROM world WHERE project = $1 AND thing = 'database'`, "p") != "1" {
		t.Errorf("the database was removed: %s", r.things("p"))
	}
	r.accept(note)
	r.wait("p", "FAILED")
}

// The note outside outlives our database. Beside a new, empty one it stops nothing while the queue was never used, and
// it does after one job: that job may be lost.
func TestANewDatabaseBesideTheNoteOfAnUnusedQueueIsNotOlder(t *testing.T) {
	ctx := context.Background()
	note := fileWitness(filepath.Join(t.TempDir(), "seen"))
	older := func(store *postgres.Store) bool {
		t.Helper()
		gate := &duework.Gate{Store: store, Witness: note}
		older, err := gate.Older(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return older
	}
	first := pgstore.New(t)
	for range 2 {
		if older(first) {
			t.Fatal("the first database is older than its own note")
		}
	}
	if seen, err := note.Seen(ctx); err != nil || seen != 0 {
		t.Errorf("noted %d, %v, before any job; want 0", seen, err)
	}
	second := newRig(t)
	if older(second.store) {
		t.Fatal("a new database is older than the note of a queue nobody used")
	}
	second.put("p", "o", "delete", nil, "close")
	if older(second.store) {
		t.Fatal("older than its own first job")
	}
	if !older(pgstore.New(t)) {
		t.Error("the one job is lost and nobody noticed")
	}
}

type deafWitness struct{}

func (deafWitness) Seen(ctx context.Context) (int64, error)  { <-ctx.Done(); return 0, ctx.Err() }
func (deafWitness) Raise(ctx context.Context, _ int64) error { <-ctx.Done(); return ctx.Err() }

// Every click goes through one function: saved, noted outside, then answered. A crash after the answer is noticed.
func TestAClickIsNotedOutsideBeforeTheAnswer(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	gate := &duework.Gate{Store: r.store, Witness: fileWitness(filepath.Join(t.TempDir(), "seen"))}
	r.put("p", "o", "delete", nil, "close", "wait", "remove")
	for range 2 { // the first look makes the note, the second raises it
		if err := gate.Open(ctx); err != nil {
			t.Fatal(err)
		}
	}
	saved := r.ask(`SELECT number FROM route_noted`)
	if err := gate.Click(ctx, r.db, func(tx *sql.Tx) error {
		ok, err := postgres.TakeBackRouteTx(ctx, tx, "p", "delete", "remove")
		if !ok {
			t.Error("not taken back")
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	r.must(`SELECT setval('route_number', $1)`, saved)
	r.must(`UPDATE route_noted SET number = $1`, saved)
	if older, err := gate.Older(ctx); err != nil || !older {
		t.Errorf("the click was lost and nobody noticed: older = %v, %v", older, err)
	}
	// the note cannot be written: the click stands and is answered
	deaf := &duework.Gate{Store: r.store, Witness: deafWitness{}}
	if err := deaf.Click(ctx, r.db, func(tx *sql.Tx) error { _, err := tx.Exec(`INSERT INTO stopped VALUES ('deaf')`); return err }); err != nil || r.ask(`SELECT count(*) FROM stopped`) != "1" {
		t.Errorf("a click while the note is silent: %v", err)
	}
	// what the click itself refuses is not saved
	refused := func(tx *sql.Tx) error { _, _ = tx.Exec(`INSERT INTO stopped VALUES ('x')`); return errGone }
	if err := gate.Click(ctx, r.db, refused); !errors.Is(err, errGone) || r.ask(`SELECT count(*) FROM stopped`) != "1" {
		t.Errorf("a refused click: %v", err)
	}
}

func docker(t *testing.T, args ...string) string {
	t.Helper()
	out, err := exec.Command("docker", args...).CombinedOutput()
	if err != nil {
		t.Fatalf("docker %v: %v %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// copies is a platform database with two copies that follow it, each in a container of its own.
type copies struct {
	t    *testing.T
	id   string
	main *world
	st   *postgres.Store
}

func (c *copies) box(name, image string, args []string, own ...string) {
	c.t.Helper()
	if err := imagepull.EnsureLocal(context.Background(), image); err != nil {
		c.t.Fatal(err)
	}
	docker(c.t, append(append(append([]string{"run", "-d", "--name", c.id + name, "--network", c.id, "-p", "127.0.0.1::5432", "-e", "POSTGRES_PASSWORD=x"}, args...), image), own...)...)
	c.t.Cleanup(func() { _ = exec.Command("docker", "rm", "-f", "-v", c.id+name).Run() })
}

func (c *copies) dsn(name string) string {
	c.t.Helper()
	return "postgres://postgres:x@" + strings.Split(docker(c.t, "port", c.id+name, "5432"), "\n")[0] + "/postgres?sslmode=disable"
}

func (c *copies) up(name string) bool {
	return exec.Command("docker", "exec", c.id+name, "pg_isready", "-h", "127.0.0.1", "-U", "postgres", "-q").Run() == nil
}

func (c *copies) count(q string) (n int) {
	_ = c.main.db.QueryRow(q).Scan(&n)
	return n
}

func newCopies(t *testing.T) *copies {
	t.Helper()
	t.Parallel()
	c := &copies{t: t, id: fmt.Sprintf("duework-copies-%d", time.Now().UnixNano())}
	docker(t, "network", "create", c.id)
	t.Cleanup(func() { _ = exec.Command("docker", "network", "rm", c.id).Run() })
	c.box("p", testimages.Postgres17Alpine, nil, "-c", "max_wal_senders=5", "-c", "wal_keep_size=1GB")
	// its first start listens on no network; the one after it does
	until(t, "the first database is up", func() bool { return c.up("p") })
	c.main, c.st = openWorld(c.dsn("p"), "test")
	t.Cleanup(func() { _, _ = c.main.db.Close(), c.st.Close() })
	docker(t, "exec", c.id+"p", "sh", "-c", `echo "host replication all all trust" >> "$PGDATA/pg_hba.conf" && psql -U postgres -c "SELECT pg_reload_conf()"`)
	for _, name := range []string{"r1", "r2"} {
		c.box(name, testimages.Postgres17Alpine, []string{"-u", "postgres", "--entrypoint", "sh"}, "-c",
			fmt.Sprintf(`until pg_basebackup -c fast -h %[1]sp -U postgres -D /tmp/d -R -d "host=%[1]sp user=postgres application_name=%[2]s"; do rm -rf /tmp/d; sleep 1; done; exec postgres -D /tmp/d -c listen_addresses='*'`, c.id, name))
	}
	until(t, "both copies follow", func() bool {
		return c.count(`SELECT count(*) FROM pg_stat_replication WHERE state = 'streaming'`) == 2 && c.up("r1") && c.up("r2")
	})
	return c
}

// Our database crashes and a copy takes over that never got the last saves. Without a synchronous copy the queue stops and
// says so; with one of two copies synchronous the save is there and nothing stops.
func TestACrashAndACopyWithoutTheLastSave(t *testing.T) {
	for _, synchronous := range []bool{false, true} {
		t.Run(fmt.Sprint("synchronous=", synchronous), func(t *testing.T) {
			c := newCopies(t)
			if synchronous {
				c.synchronous()
			}
			err := c.switchAfterACrash(synchronous)
			if older := errors.Is(err, duework.ErrDatabaseIsOlder); older == synchronous || synchronous && err != nil {
				t.Errorf("after the switch the queue says: %v", err)
			}
		})
	}
}

func (c *copies) synchronous() {
	c.main.must(`ALTER SYSTEM SET synchronous_standby_names = 'ANY 1 (r1, r2)'`)
	c.main.must(`SELECT pg_reload_conf()`)
	until(c.t, "the copies are synchronous", func() bool {
		return c.count(`SELECT count(*) FROM pg_stat_replication WHERE sync_state = 'quorum'`) == 2
	})
}

// switchAfterACrash cuts one copy off (without a synchronous one: both), saves the last note and shows it outside, and then the
// first one crashes. It answers what the queue says on the copy that takes over.
func (c *copies) switchAfterACrash(synchronous bool) error {
	ctx, gate := context.Background(), duework.Gate{Store: c.st, Witness: fileWitness(filepath.Join(c.t.TempDir(), "seen"))}
	noted := func(number int) {
		c.main.must(`SELECT setval('route_number', $1)`, number)
		if err := gate.Open(ctx); err != nil {
			c.t.Fatal(err)
		}
	}
	noted(1000)
	until(c.t, "both copies have it", func() bool {
		return c.count(`SELECT count(*) FROM pg_stat_replication WHERE replay_lsn >= pg_current_wal_lsn()`) == 2
	})
	docker(c.t, "network", "disconnect", c.id, c.id+"r1")
	if !synchronous {
		docker(c.t, "network", "disconnect", c.id, c.id+"r2")
	}
	noted(2000)
	docker(c.t, "kill", c.id+"p")
	if !synchronous {
		docker(c.t, "network", "connect", c.id, c.id+"r2")
	}
	docker(c.t, "exec", "-u", "postgres", c.id+"r2", "pg_ctl", "promote", "-D", "/tmp/d")
	next, err := postgres.NewWithMaxConns(c.dsn("r2"), 3)
	if err != nil {
		c.t.Fatal(err)
	}
	c.t.Cleanup(func() { _ = next.Close() })
	gate.Store = next
	return gate.Open(ctx)
}

// Why the stop does not compare the sequence: after a crash, and so after a restore, it is ahead of what was given out.
func TestASequenceIsAheadAfterTheLogWasReplayed(t *testing.T) {
	t.Parallel()
	c := &copies{t: t, id: fmt.Sprintf("duework-sequence-%d", time.Now().UnixNano())}
	docker(t, "network", "create", c.id)
	t.Cleanup(func() { _ = exec.Command("docker", "network", "rm", c.id).Run() })
	c.box("p", testimages.Postgres16Alpine, nil)
	until(t, "the database is up", func() bool { return c.up("p") })
	ask := func(q string) string { return docker(t, "exec", c.id+"p", "psql", "-U", "postgres", "-tAqc", q) }
	ask("CREATE SEQUENCE n")
	ask("CREATE TABLE noted AS SELECT 3 AS number")
	ask("SELECT nextval('n'), nextval('n'), nextval('n')")
	docker(t, "kill", "-s", "KILL", c.id+"p")
	docker(t, "start", c.id+"p")
	until(t, "the database is up again", func() bool { return c.up("p") })
	if seq, row := ask("SELECT last_value FROM n"), ask("SELECT number FROM noted"); seq == "3" || row != "3" {
		t.Errorf("after the crash the sequence says %s, the row %s", seq, row)
	}
}
