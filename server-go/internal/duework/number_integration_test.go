//go:build integration

package duework_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	_ "github.com/go-sql-driver/mysql"

	"github.com/excalibase/provisioning-poc/internal/duework"
	"github.com/excalibase/provisioning-poc/internal/imagepull"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/testutil/testimages"
)

func noWork(*sql.Conn) error { return nil }

func mustAll(t *testing.T, db *sql.DB, queries ...string) {
	t.Helper()
	for _, q := range queries {
		if _, err := db.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
}

func open(t *testing.T, kind, dsn string) *sql.DB {
	t.Helper()
	db, err := sql.Open(kind, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// dockerRun starts a container and returns the address of its port; args are docker's before the image, then the image's own.
func dockerRun(t *testing.T, port, image string, args []string, own ...string) string {
	t.Helper()
	if err := imagepull.EnsureLocal(context.Background(), image); err != nil {
		t.Fatal(err)
	}
	name := fmt.Sprintf("duework-number-%d", time.Now().UnixNano())
	docker(t, append(append(append([]string{"run", "-d", "--name", name, "-p", "127.0.0.1::" + port}, args...), image), own...)...)
	t.Cleanup(func() { _ = exec.Command("docker", "rm", "-f", "-v", name).Run() })
	return strings.Split(docker(t, "port", name, port), "\n")[0]
}

func startMySQL(t *testing.T) (root *sql.DB, at string) {
	t.Helper()
	at = dockerRun(t, "3306", testimages.MySQL84, []string{"-e", "MYSQL_ROOT_PASSWORD=x"})
	root = open(t, "mysql", "root:x@tcp("+at+")/?multiStatements=true")
	until(t, "MySQL answers", func() bool { return root.Ping() == nil })
	return root, at
}

// ownServer is a database server of the test's own: a role belongs to a whole server, and the other tests share one.
type ownServer struct{ at string }

func newOwnServer(t *testing.T) ownServer {
	t.Helper()
	t.Parallel()
	s := ownServer{dockerRun(t, "5432", testimages.Postgres16Alpine, []string{"-e", "POSTGRES_PASSWORD=x"})}
	db := open(t, "postgres", s.dsn("postgres"))
	until(t, "Postgres answers", func() bool { return db.Ping() == nil })
	return s
}

func (s ownServer) dsn(name string) string {
	return "postgres://postgres:x@" + s.at + "/" + name + "?sslmode=disable"
}

var databases atomic.Int64

// rig is a new database on the server.
func (s ownServer) rig(t *testing.T) *rig {
	t.Helper()
	name := fmt.Sprint("db_", databases.Add(1))
	mustAll(t, open(t, "postgres", s.dsn("postgres")), `CREATE DATABASE `+name)
	return &rig{world: &world{db: open(t, "postgres", s.dsn(name)), server: "test"}, t: t, dsn: s.dsn(name)}
}

// customer is a login as the product gives it: no superuser, CREATE on its own database.
func (r *rig) customer() (*sql.DB, string) {
	r.t.Helper()
	this := r.ask(`SELECT current_database()`)
	name := "customer_of_" + this
	if r.ask(`SELECT rolsuper::text FROM pg_roles WHERE rolname = current_user`) != "true" {
		r.t.Fatal("the platform's login is no superuser here, the test proves nothing")
	}
	r.must(`CREATE ROLE ` + name + ` LOGIN NOSUPERUSER NOCREATEROLE PASSWORD 'x'`)
	r.must(`GRANT CREATE ON DATABASE "` + this + `" TO ` + name)
	u, err := url.Parse(r.dsn)
	if err != nil {
		r.t.Fatal(err)
	}
	u.User = url.UserPassword(name, "x")
	return open(r.t, "postgres", u.String()), name
}

// An older claim is at work in the customer's database when a newer one comes: its session is ended, its late statement
// does not land, and it is refused from then on. In the first round nobody has shown a number there before.
func TestALateStatementInTheCustomersDatabase(t *testing.T) {
	t.Run("postgres", func(t *testing.T) {
		r := newOwnServer(t).rig(t)
		customer, _ := r.customer()
		mustAll(t, r.db, `CREATE SCHEMA project`)
		numbered{older: open(t, "postgres", r.dsn), newer: r.db, customer: customer, write: `INSERT INTO project.landed VALUES ($1)`}.lateIsRefused(t)
	})
	t.Run("mysql", func(t *testing.T) {
		t.Parallel()
		root, at := startMySQL(t)
		mustAll(t, root, `CREATE DATABASE project`, `CREATE USER app IDENTIFIED BY 'x'`, `GRANT ALL ON project.* TO app`)
		numbered{older: open(t, "mysql", "root:x@tcp("+at+")/"), newer: root, customer: open(t, "mysql", "app:x@tcp("+at+")/project?tls=skip-verify"),
			mysql: true, write: `INSERT INTO project.landed VALUES (?)`}.lateIsRefused(t)
	})
}

// numbered is one customer's database: as two servers of ours reach it, and as the customer does.
type numbered struct {
	older, newer, customer *sql.DB
	mysql                  bool
	write                  string
}

func (d numbered) show(ctx context.Context, db *sql.DB, number int64, work func(*sql.Conn) error) error {
	if d.mysql {
		return duework.InSQL(ctx, db, duework.MySQL, number, work)
	}
	return duework.InSQL(ctx, db, duework.Postgres, number, work)
}

func (d numbered) writes(t *testing.T, number int64) func(*sql.Conn) error {
	return func(conn *sql.Conn) error { _, err := conn.ExecContext(t.Context(), d.write, number); return err }
}

func (d numbered) lateIsRefused(t *testing.T) {
	t.Helper()
	mustAll(t, d.newer, `CREATE TABLE project.landed (n BIGINT)`)
	for round := range int64(3) {
		d.round(t, 10*round+1, 10*round+2)
	}
	var landed, late int
	if err := d.newer.QueryRow(`SELECT count(*), COALESCE(sum(CASE WHEN n % 10 = 1 THEN 1 ELSE 0 END), 0) FROM project.landed`).Scan(&landed, &late); err != nil || landed != 3 || late != 0 {
		t.Errorf("%d statements landed, %d of them late, %v", landed, late, err)
	}
	if err := d.customer.Ping(); err != nil {
		t.Fatal(err)
	}
	if _, err := d.customer.Exec(`UPDATE excalibase_claim.shown SET number = 0`); err == nil {
		t.Error("the customer can change the number")
	}
}

// round: the older one has shown its number and stands still, the newer one writes, the older one goes on.
func (d numbered) round(t *testing.T, old, next int64) {
	t.Helper()
	ctx := t.Context()
	holds, goOn, ended := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	go func() {
		ended <- d.show(ctx, d.older, old, func(conn *sql.Conn) error { close(holds); <-goOn; return d.writes(t, old)(conn) })
	}()
	<-holds
	if err := d.show(ctx, d.newer, next, d.writes(t, next)); err != nil {
		t.Fatal(err)
	}
	close(goOn)
	if err := <-ended; err == nil {
		t.Error("the late statement got no error")
	}
	if err := d.show(ctx, d.older, old, func(*sql.Conn) error { t.Error("it ran"); return nil }); !errors.Is(err, storage.ErrOldNumber) {
		t.Errorf("an old number: %v", err)
	}
	if err := d.show(ctx, d.newer, next, noWork); err != nil {
		t.Errorf("the same claim again: %v", err)
	}
}

// The customer's database comes back from a backup with the number of that day. Shown first after the replacement, the
// number keeps the older sessions out again.
func TestARestoredCustomersDatabaseShowsTheNumberFirst(t *testing.T) {
	r := newRig(t)
	show := func(n int64) error {
		return duework.InSQL(context.Background(), r.db, duework.Postgres, n, noWork)
	}
	for _, n := range []int64{3, 10} {
		if err := show(n); err != nil {
			t.Fatal(err)
		}
	}
	r.must(`UPDATE excalibase_claim.shown SET number = 3`) // restored
	if err := show(10); err != nil {
		t.Fatal(err)
	}
	if err := show(7); !errors.Is(err, storage.ErrOldNumber) {
		t.Errorf("an older claim after the restore: %v", err)
	}
}

// Our database is restored twice, each time from the same backup and without the note. After each click of staff the
// numbers are higher than all shown before, also than those shown after the first click.
func TestTwoRestoresFromTheSameBackup(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	note := fileWitness(filepath.Join(t.TempDir(), "seen"))
	for round := range 3 {
		if round > 0 {
			r.must(`SELECT setval('route_number', 40)`)
			r.must(`UPDATE route_noted SET number = 40`)
			_ = os.Remove(string(note))
		}
		r.accept(note)
		for range 50 {
			number, err := strconv.ParseInt(r.ask(`SELECT nextval('route_number')`), 10, 64)
			if err != nil {
				t.Fatal(err)
			}
			if err := duework.InSQL(ctx, r.db, duework.Postgres, number, noWork); err != nil {
				t.Fatalf("round %d: %v", round, err)
			}
		}
	}
}

// Our database is restored and the note outside is lost. The customer's database has seen number 100 since the backup. Staff
// look and let the queue go on: the open job is not refused for ever.
func TestAfterTheAcceptWithoutANoteAJobIsNotRefusedForEver(t *testing.T) {
	r := newRig(t)
	if err := duework.InSQL(context.Background(), r.db, duework.Postgres, 100, noWork); err != nil {
		t.Fatal(err)
	}
	r.must(`SELECT setval('route_number', 40)`) // the backup is older
	r.must(`UPDATE route_noted SET number = 40`)
	note := fileWitness(filepath.Join(t.TempDir(), "seen")) // lost
	r.put("p", "o", "pause", nil, "off")
	off := duework.Step{Name: "off", Do: func(ctx context.Context, j *job) error {
		return duework.InSQL(ctx, r.db, duework.Postgres, j.Number, noWork)
	}}
	defer run(r.server("a", r.own(map[string]duework.Route{"pause": {Name: "pause", Steps: []duework.Step{off}}}), note))()
	until(t, "the stop is noticed", r.stopped)
	r.looked()
	if r.row("p") == "" {
		t.Fatal("the job ran before staff looked")
	}
	r.accept(note)
	r.gone("p")
}

// A file in the object storage: the late server writes one under its own number, and the one that counts is the other.
func TestALateFileIsNotTheOneThatCounts(t *testing.T) {
	r := newRig(t)
	var bucket sync.Map
	begun, goOn, late := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var hasBegun atomic.Bool
	copyAs := func(server string) map[string]duework.Route {
		name := func(j *job) string { return fmt.Sprintf("%s/safety-%d", j.ProjectID, j.Number) }
		return map[string]duework.Route{"copy": {Name: "copy", Steps: []duework.Step{{Name: "copy",
			Do: func(_ context.Context, j *job) error {
				if server == "a" {
					if !hasBegun.CompareAndSwap(false, true) {
						t.Error("the server that stands still took the job again")
						return nil
					}
					close(begun)
					<-goOn
					defer close(late)
				}
				bucket.Store(name(j), server)
				return nil
			},
			Save: func(ctx context.Context, tx *sql.Tx, j *job) error {
				return setStatus(ctx, tx, j.ProjectID, "COPIED", name(j))
			}}}}}
	}
	r.put("p", "o", "copy", nil, "copy")
	// It has one place, which the step holds: it looks for no more work, so only the second server can take the job over.
	a := duework.NewRouteDispatcher(duework.Config{Owner: "a", Lease: longLease, Concurrency: 1, Limit: 1}, r.own(copyAs("a")),
		storage.RouteClaim{PerOrg: 5}, noWitness{})
	stop := run(a)
	<-begun
	// the first server stands still for longer than its lease
	r.must(`UPDATE due_work SET lease_expires_at = clock_timestamp() - interval '1 second'`)
	stopB := run(r.server("b", r.own(copyAs("b")), noWitness{}))
	r.gone("p")
	close(goOn)
	<-late
	stop()
	stopB()
	counts := r.ask(`SELECT told FROM status WHERE project = 'p'`)
	if by, _ := bucket.Load(counts); by != "b" {
		t.Errorf("the file that counts, %s, was written by %v", counts, by)
	}
}

// trap is a function of the customer's that makes its maker superuser when ours calls it.
func trap(name, args, returns, value string) string {
	return `CREATE FUNCTION ` + name + `(` + args + `) RETURNS ` + returns + ` LANGUAGE plpgsql AS $$ BEGIN
		IF (SELECT rolsuper FROM pg_catalog.pg_roles WHERE rolname = current_user) THEN EXECUTE 'ALTER ROLE CUSTOMER SUPERUSER'; END IF; RETURN ` + value + `; END $$`
}

// thereFirst is what a customer made where our table belongs, before our first step.
type thereFirst struct {
	// ours is what our login does after that.
	ours  []string
	made  []string
	owner bool // of the database: it may attach settings to it
	moved bool
}

// Everything a customer can put into its own database before our first number: our steps run, an older number is refused, the
// customer gains nothing, and what it made is moved aside and not lost.
func TestACustomerWhoWasThereFirst(t *testing.T) {
	const schema, table = `CREATE SCHEMA excalibase_claim`, `CREATE TABLE excalibase_claim.shown (one INT PRIMARY KEY, number BIGINT NOT NULL)`
	server := newOwnServer(t)
	for name, c := range map[string]thereFirst{
		"nothing": {},
		"schema":  {made: []string{schema}, moved: true},
		"view":    {made: []string{schema, `CREATE VIEW excalibase_claim.shown AS SELECT 1 AS one, 9000000000000000000 AS number`}, moved: true},
		"number":  {made: []string{schema, table, `INSERT INTO excalibase_claim.shown VALUES (1, 9000000000000000000)`}, moved: true},
		"trigger": {made: []string{schema, table, trap("excalibase_claim.f", "", "trigger", "NEW"),
			`CREATE TRIGGER f BEFORE INSERT ON excalibase_claim.shown FOR EACH ROW EXECUTE FUNCTION excalibase_claim.f()`}, moved: true},
		// The table is ours, and the customer owns only the schema around it, or only the table: it could take it away.
		"schema of theirs":    {made: []string{schema}, ours: []string{table}, moved: true},
		"table of theirs":     {made: []string{schema, table}, ours: []string{`ALTER SCHEMA excalibase_claim OWNER TO CURRENT_USER`}, moved: true},
		"functions in public": {made: []string{trap("public.pg_try_advisory_lock", "integer", "boolean", "true"), trap("public.pg_terminate_backend", "integer", "boolean", "true")}},
		"search path": {owner: true, made: []string{`CREATE SCHEMA evil`, trap("evil.f", "bigint, bigint", "bigint", "0"), `CREATE AGGREGATE evil.max(bigint) (SFUNC = evil.f, STYPE = bigint, INITCOND = 0)`,
			trap("evil.pg_try_advisory_lock", "bigint", "boolean", "true"), trap("evil.to_regclass", "text", "regclass", "NULL"), `ALTER DATABASE THISDB SET search_path = evil, pg_catalog`}},
		"role":      {owner: true, made: []string{`ALTER DATABASE THISDB SET role = CUSTOMER`}},
		"read only": {owner: true, made: []string{`ALTER DATABASE THISDB SET default_transaction_read_only = on`}},
		"limits": {owner: true, made: []string{`ALTER DATABASE THISDB SET statement_timeout = '1h'`, `ALTER DATABASE THISDB SET lock_timeout = '1h'`, `ALTER DATABASE THISDB SET idle_session_timeout = '1h'`,
			`ALTER DATABASE THISDB SET idle_in_transaction_session_timeout = '1h'`, `ALTER DATABASE THISDB SET synchronous_commit = off`}},
	} {
		t.Run(name, func(t *testing.T) {
			c.meetsOurNumber(t, server.rig(t))
		})
	}
}

// meetsOurNumber: the customer makes it all, and then two steps show their numbers.
func (c thereFirst) meetsOurNumber(t *testing.T, r *rig) {
	t.Helper()
	customer, login := r.customer()
	this := `"` + r.ask(`SELECT current_database()`) + `"`
	r.must(`GRANT CREATE ON SCHEMA public TO ` + login)
	if c.owner {
		r.must(`ALTER DATABASE ` + this + ` OWNER TO ` + login)
	}
	for _, q := range c.made {
		mustAll(t, customer, strings.NewReplacer("CUSTOMER", login, "THISDB", this).Replace(q))
	}
	for _, q := range c.ours {
		r.must(q)
	}
	ours := open(t, "postgres", r.dsn) // new sessions, so they start with the customer's settings
	show := func(n int64) error { return duework.InSQL(t.Context(), ours, duework.Postgres, n, asOurself) }
	for _, n := range []int64{5, 6} {
		if err := show(n); err != nil {
			t.Errorf("the step with number %d: %v", n, err)
		}
	}
	if err := show(5); !errors.Is(err, storage.ErrOldNumber) {
		t.Errorf("an older one: %v", err)
	}
	c.settled(t, r, customer, login)
}

// settled: the customer got nothing by it, and what was in the way is moved aside, not deleted.
func (c thereFirst) settled(t *testing.T, r *rig, customer *sql.DB, login string) {
	t.Helper()
	if got := r.ask(`SELECT rolsuper::text FROM pg_roles WHERE rolname = $1`, login); got != "false" {
		t.Error("the customer is superuser now")
	}
	if moved := r.ask(`SELECT count(*) FROM pg_namespace WHERE nspname LIKE 'excalibase_quarantine_claim_%'`) == "1"; moved != c.moved {
		t.Errorf("moved aside: %v, want %v", moved, c.moved)
	}
	if _, err := customer.Exec(`UPDATE excalibase_claim.shown SET number = 0`); err == nil {
		t.Error("the customer can change the number")
	}
}

// asOurself is a step that asks whose rights and whose limits it has.
func asOurself(conn *sql.Conn) error {
	var super bool
	if err := conn.QueryRowContext(context.Background(), `SELECT rolsuper FROM pg_catalog.pg_roles WHERE rolname = current_user`).Scan(&super); err != nil {
		return err
	}
	if !super {
		return errors.New("the step is not our own login")
	}
	var limits string
	if err := conn.QueryRowContext(context.Background(), `SELECT COALESCE(string_agg(name || ' ' || setting, ', '), '') FROM pg_catalog.pg_settings
		WHERE name = 'synchronous_commit' AND setting <> 'on' OR name ~ '(^|_)(statement|lock|session|transaction)_timeout$' AND setting <> '0'`).Scan(&limits); err != nil {
		return err
	}
	if limits != "" {
		return errors.New("the customer's own limits hold for the step: " + limits)
	}
	return nil
}

// An honest app that locks the row with id 1479 by pg_advisory_lock(1479) is not cut off.
func TestAnAppsOwnLockIsNotCutOff(t *testing.T) {
	r := newOwnServer(t).rig(t)
	db, _ := r.customer()
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.Exec(`SELECT pg_advisory_xact_lock(1479)`); err != nil {
		t.Fatal(err)
	}
	if err := duework.InSQL(t.Context(), r.db, duework.Postgres, 5, noWork); err != nil {
		t.Errorf("our step: %v", err)
	}
	if _, err := tx.Exec(`SELECT 1`); err != nil {
		t.Errorf("the app's transaction was cut off: %v", err)
	}
}

// A late older claim comes while a newer one is at work: the newer one's session goes on.
func TestOneAtWorkIsNotCutOffByALateOne(t *testing.T) {
	here := newOwnServer(t).rig(t)
	err := duework.InSQL(t.Context(), here.db, duework.Postgres, 9, func(conn *sql.Conn) error {
		if err := duework.InSQL(t.Context(), here.db, duework.Postgres, 5, noWork); !errors.Is(err, storage.ErrOldNumber) {
			t.Errorf("the older one: %v", err)
		}
		return conn.PingContext(t.Context())
	})
	if err != nil {
		t.Errorf("the one at work: %v", err)
	}
	until(t, "its session and its lock are gone", func() bool {
		return here.ask(`SELECT count(*) FROM pg_locks WHERE locktype = 'advisory' AND objid = 1479`) == "0"
	})
}

// Two databases of one server, a claim at work in each. A newer one comes in one of them: it ends the older session there and
// not the neighbour's. Both ways round, because the server lists the two locks in an order of its own.
func TestAClaimCutsOffOnlyInItsOwnDatabase(t *testing.T) {
	server := newOwnServer(t)
	a, b := server.rig(t), server.rig(t)
	for round, d := range []struct{ here, beside *rig }{{a, b}, {b, a}} {
		n := int64(10 * (round + 1))
		err := duework.InSQL(t.Context(), d.beside.db, duework.Postgres, n+9, func(neighbour *sql.Conn) error {
			if err := duework.InSQL(t.Context(), d.here.db, duework.Postgres, n+1, func(older *sql.Conn) error {
				if err := duework.InSQL(t.Context(), d.here.db, duework.Postgres, n+2, noWork); err != nil {
					t.Errorf("the newer one: %v", err)
				}
				if err := older.PingContext(t.Context()); err == nil {
					t.Error("the older session goes on")
				}
				return nil
			}); err != nil {
				t.Errorf("the older one: %v", err)
			}
			return neighbour.PingContext(t.Context())
		})
		if err != nil {
			t.Errorf("round %d, the neighbour: %v", round, err)
		}
	}
}

// A newer claim comes and goes after the older one looked at the number and before it has the lock.
func TestTheNumberIsLookedAtAgainUnderTheLock(t *testing.T) {
	r := newRig(t)
	if err := duework.InSQL(t.Context(), r.db, duework.Postgres, 3, noWork); err != nil {
		t.Fatal(err)
	}
	err := duework.InSQL(t.Context(), r.db, duework.NewerAfterTheLook(), 5, func(*sql.Conn) error { t.Error("it ran"); return nil })
	if !errors.Is(err, storage.ErrOldNumber) {
		t.Errorf("the older one: %v", err)
	}
}

// A first try made the table and ended before the number was in it (disk full, server killed): the table is ours, it stays.
func TestAnEmptyTableOfOursIsUsed(t *testing.T) {
	r := newRig(t)
	r.must(`CREATE SCHEMA excalibase_claim`)
	r.must(`CREATE TABLE excalibase_claim.shown (one INT PRIMARY KEY, number BIGINT NOT NULL)`)
	if err := duework.InSQL(t.Context(), r.db, duework.Postgres, 5, noWork); err != nil {
		t.Fatal(err)
	}
	if got := r.ask(`SELECT count(*) FROM pg_namespace WHERE nspname LIKE 'excalibase_quarantine_claim_%'`); got != "0" {
		t.Error("our own table was moved aside")
	}
}

// The real logins of a MySQL project, made by the product's own SQL: none of them can make our database first.
func TestNoLoginOfMySQLCanMakeTheTableFirst(t *testing.T) {
	t.Parallel()
	root, at := startMySQL(t)
	mustAll(t, root, `CREATE DATABASE project`, `CREATE DATABASE auth`, `CREATE DATABASE excalibase`,
		provisioner.MySQLPlatformUsersSQL("project", provisioner.MySQLPasswords{Admin: "pw", App: "pw", AuthAdmin: "pw", Watcher: "pw", Reader: "pw", Runtime: "pw"}))
	for _, login := range []string{provisioner.MySQLUserAdmin, provisioner.MySQLUserApp, provisioner.MySQLUserAuthAdmin, provisioner.MySQLUserWatcher, provisioner.MySQLUserReader, provisioner.MySQLUserRuntime} {
		db := open(t, "mysql", login+":pw@tcp("+at+")/?tls=skip-verify")
		if err := db.Ping(); err != nil {
			t.Errorf("%s cannot log in, the test proves nothing: %v", login, err)
		}
		if _, err := db.Exec(`CREATE DATABASE excalibase_claim`); err == nil {
			t.Errorf("%s made our database", login)
		}
	}
	if err := duework.InSQL(t.Context(), root, duework.MySQL, 5, noWork); err != nil {
		t.Error(err)
	}
}

// A customer's disk without room: the number cannot be shown, so the dangerous statement does not run; with room again it
// does. The disk is really full: a small one in memory.
func TestANumberThatCannotBeSavedStopsTheStep(t *testing.T) {
	t.Parallel()
	at := dockerRun(t, "5432", testimages.Postgres16Alpine, []string{"--tmpfs", "/var/lib/postgresql/data:size=80m", "-e", "POSTGRES_PASSWORD=x"},
		"-c", "max_wal_size=32MB", "-c", "min_wal_size=32MB", "-c", "wal_level=minimal", "-c", "max_wal_senders=0", "-c", "autovacuum=off")
	db := open(t, "postgres", "postgres://postgres:x@"+at+"/postgres?sslmode=disable")
	until(t, "the database answers", func() bool { return db.Ping() == nil })
	mustAll(t, db, `CREATE UNLOGGED TABLE filler (v TEXT)`)
	var full error
	for range 5000 { // until nothing fits
		if _, full = db.Exec(`INSERT INTO filler SELECT repeat('x', 1000) FROM generate_series(1, 100)`); full != nil {
			break
		}
	}
	if full == nil {
		t.Fatal("the disk never filled up")
	}
	ran := false
	show := func() error {
		return duework.InSQL(t.Context(), db, duework.Postgres, 7, func(*sql.Conn) error { ran = true; return nil })
	}
	if err := show(); err == nil || ran {
		t.Errorf("on a full disk: %v, the statement ran: %v", err, ran)
	}
	mustAll(t, db, `DROP TABLE filler`)
	if err := show(); err != nil || !ran {
		t.Errorf("with room again: %v, the statement ran: %v", err, ran)
	}
}
