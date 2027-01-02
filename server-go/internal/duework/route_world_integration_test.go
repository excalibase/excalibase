//go:build integration

package duework_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/duework"
	"github.com/excalibase/provisioning-poc/internal/ours"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/storage/postgres"
	"github.com/excalibase/provisioning-poc/internal/testutil/pgstore"
)

const (
	// shortLease is for a test in which another server has to take over; in all others a slow machine must not lose a row.
	shortLease = 2 * time.Second
	longLease  = time.Minute
	// patience is how long a test waits for what has to come. It says nothing about how fast that is.
	patience = 3 * time.Minute
)

// The pretend outside world: things in a cluster, a vault, one machine per disk.
const worldSQL = `
CREATE TABLE world (project TEXT, thing TEXT, name TEXT, machine TEXT DEFAULT '', PRIMARY KEY (project, thing, name));
CREATE TABLE machines (name TEXT PRIMARY KEY, up BOOLEAN); INSERT INTO machines VALUES ('m1', true), ('m2', true);
CREATE TABLE status (project TEXT PRIMARY KEY, status TEXT, told TEXT DEFAULT '');
-- id and over come from one sequence, so their order is the order of the calls
CREATE TABLE calls (at TIMESTAMPTZ DEFAULT clock_timestamp(), ended TIMESTAMPTZ, over BIGINT, project TEXT, step TEXT, undo BOOLEAN, server TEXT, id SERIAL);
CREATE TABLE killed (n SERIAL, what TEXT);
CREATE TABLE stopped (org TEXT);
CREATE TABLE history (row TEXT);
CREATE FUNCTION keep() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN INSERT INTO history VALUES (NEW::text); RETURN NEW; END $$;
CREATE TRIGGER keep AFTER INSERT OR UPDATE ON due_work FOR EACH ROW EXECUTE FUNCTION keep();`

type world struct {
	db     *sql.DB
	server string
	// kill is step:point:times; the process kills itself there.
	kill    string
	slow    time.Duration
	pretend pretend
	fail    string // step:times
}

func (w *world) must(q string, args ...any) {
	if _, err := w.db.Exec(q, args...); err != nil {
		panic(fmt.Sprintf("%s: %v", q, err))
	}
}

func (w *world) at(project, step, point string) {
	if only := os.Getenv("KILLPROJECT"); only != "" && only != project {
		return
	}
	parts := strings.Split(w.kill, ":")
	if len(parts) != 3 || parts[0] != step || parts[1] != point {
		return
	}
	var n int
	_ = w.db.QueryRow(`SELECT count(*) FROM killed`).Scan(&n)
	if times, _ := strconv.Atoi(parts[2]); n < times {
		w.must(`INSERT INTO killed (what) VALUES ($1)`, w.kill)
		_ = syscall.Kill(os.Getpid(), syscall.SIGKILL)
		select {}
	}
}

// step wraps one piece of work: noted, killable before, half way and after, slow or failing on order.
func (w *world) step(ctx context.Context, project, name string, undo bool, first, second func() error) error {
	tag := name
	if undo {
		tag = "undo-" + name
	}
	var id int
	if err := w.db.QueryRow(`INSERT INTO calls (project, step, undo, server) VALUES ($1, $2, $3, $4) RETURNING id`, project, name, undo, w.server).Scan(&id); err != nil {
		return err
	}
	defer func() {
		_, _ = w.db.Exec(`UPDATE calls SET ended = clock_timestamp(), over = nextval('calls_id_seq') WHERE id = $1`, id)
	}()
	if err := w.asks(ctx, project+"/"+tag); err != nil {
		return err
	}
	if w.saysNo(project, name, tag, undo) {
		_ = first()
		return fmt.Errorf("step %s said no", name)
	}
	if err := first(); err != nil {
		return err
	}
	w.at(project, tag, "half")
	if err := w.takesLong(ctx, tag); err != nil {
		return err
	}
	return second()
}

// saysNo: FAIL names a step, how often it fails and how.
func (w *world) saysNo(project, name, tag string, undo bool) bool {
	parts, only := strings.Split(w.fail, ":"), os.Getenv("FAILPROJECT")
	if parts[0] != tag || only != "" && only != project {
		return false
	}
	var n int
	_ = w.db.QueryRow(`SELECT count(*) FROM calls WHERE project = $1 AND step = $2 AND undo = $3`, project, name, undo).Scan(&n)
	times, _ := strconv.Atoi(parts[1])
	if n <= times && parts[2] == "panic" {
		panic("step broke")
	}
	return n <= times
}

func (w *world) takesLong(ctx context.Context, tag string) error {
	if only := os.Getenv("SLOWSTEP"); w.slow == 0 || only != "" && only != tag {
		return nil
	}
	select {
	case <-time.After(w.slow):
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (w *world) make(project, thing, name, machine string) error {
	_, err := w.db.Exec(`INSERT INTO world VALUES ($1, $2, $3, $4) ON CONFLICT DO NOTHING`, project, thing, name, machine)
	return err
}

func (w *world) drop(project, thing string) error {
	_, err := w.db.Exec(`DELETE FROM world WHERE project = $1 AND thing = $2`, project, thing)
	return err
}

func (w *world) up(machine string) (up bool) {
	_ = w.db.QueryRow(`SELECT up FROM machines WHERE name = $1`, machine).Scan(&up)
	return up
}

func (w *world) diskMachine(project, thing string) (machine string) {
	_ = w.db.QueryRow(`SELECT machine FROM world WHERE project = $1 AND thing = $2 LIMIT 1`, project, thing).Scan(&machine)
	return machine
}

func nothing() error { return nil }

func setStatus(ctx context.Context, tx *sql.Tx, project, status, told string) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO status VALUES ($1, $2, $3) ON CONFLICT (project) DO UPDATE SET status = $2, told = $3`, project, status, told)
	return err
}

type job = storage.RouteJob

func (w *world) plain(name, thing string) duework.Step {
	return duework.Step{Name: name,
		Do: func(ctx context.Context, j *job) error {
			return w.step(ctx, j.ProjectID, name, false, func() error { return w.make(j.ProjectID, thing, "a", "") }, func() error { return w.make(j.ProjectID, thing, "b", "") })
		},
		Undo: func(ctx context.Context, j *job) error {
			return w.step(ctx, j.ProjectID, name, true, func() error {
				_, err := w.db.Exec(`DELETE FROM world WHERE project = $1 AND thing = $2 AND name = 'a'`, j.ProjectID, thing)
				return err
			},
				func() error { return w.drop(j.ProjectID, thing) })
		}}
}

// routes are pretend ones: create turns round after 3 failures, restore too, delete and pause only go forward.
func (w *world) routes() map[string]duework.Route {
	made := func(thing, name string) func(*job) error {
		return func(j *job) error { return w.make(j.ProjectID, thing, name, "") }
	}
	open := w.plain("open", "port")
	open.Save = func(ctx context.Context, tx *sql.Tx, j *job) error {
		return setStatus(ctx, tx, j.ProjectID, "OPENING", "")
	}
	// closed is the first step of whatever takes a database away: it works while the machine is off, so when the machine
	// comes back nothing is open before the saved job has run.
	closed := duework.Step{Name: "close", Do: w.call("close", false, nil, w.dropped("port")), Undo: w.call("close", true, nil, made("port", "a"))}
	opened := duework.Step{Name: "opened", Do: w.call("opened", false, nil, made("port", "a"))}
	return map[string]duework.Route{
		"create":  {Name: "create", GoesOn: true, Tries: 3, Opens: true, Steps: append(w.createSteps(), open), Ended: endsAs("READY", "FAILED")},
		"delete":  {Name: "delete", Steps: []duework.Step{w.goneStep("close", "port"), w.goneStep("database", "database"), w.goneStep("copy", "copy"), w.goneStep("disk", "newdisk"), w.goneStep("vault", "secret")}, Ended: endsAs("GONE", "")},
		"pause":   {Name: "pause", GoesOn: true, Steps: []duework.Step{closed, w.onItsDisk("backup", made("backup", "last")), w.goneStep("stop", "database")}, Ended: endsAs("PAUSED", "")},
		"resume":  {Name: "resume", GoesOn: true, Opens: true, Steps: []duework.Step{w.onItsDisk("start", made("database", "new")), opened}, Ended: endsAs("READY", "")},
		"restore": {Name: "restore", Tries: 3, Opens: true, Steps: append([]duework.Step{closed}, append(w.restoreSteps(), opened)...), Ended: endsAs("READY", "RESTORE_FAILED")},
	}
}

func endsAs(good, bad string) func(context.Context, *sql.Tx, *job, bool) error {
	return func(ctx context.Context, tx *sql.Tx, j *job, undone bool) error {
		if undone {
			return setStatus(ctx, tx, j.ProjectID, bad, "it did not work, everything is as before")
		}
		return setStatus(ctx, tx, j.ProjectID, good, "")
	}
}

// call is one side of a step: what it looks at or makes first, and what it does then.
func (w *world) call(name string, undo bool, first, second func(*job) error) func(context.Context, *job) error {
	on := func(do func(*job) error, j *job) func() error {
		if do == nil {
			return nothing
		}
		return func() error { return do(j) }
	}
	return func(ctx context.Context, j *job) error {
		return w.step(ctx, j.ProjectID, name, undo, on(first, j), on(second, j))
	}
}

func (w *world) dropped(thing string) func(*job) error {
	return func(j *job) error { return w.drop(j.ProjectID, thing) }
}

// reaches asks that the machine with this disk is up.
func (w *world) reaches(disk, otherwise string) func(*job) error {
	return func(j *job) error {
		if !w.up(w.diskMachine(j.ProjectID, disk)) {
			return duework.Away(300*time.Millisecond, otherwise)
		}
		return nil
	}
}

func (w *world) goneStep(name, thing string) duework.Step {
	return duework.Step{Name: name, Do: w.call(name, false, func(j *job) error {
		if m := w.diskMachine(j.ProjectID, thing); m != "" && !w.up(m) {
			return duework.Away(300*time.Millisecond, "the machine with the disk is away")
		}
		return nil
	}, w.dropped(thing))}
}

func (w *world) onItsDisk(name string, then func(*job) error) duework.Step {
	return duework.Step{Name: name, Do: w.call(name, false, w.reaches("newdisk", "the machine with the disk is away"), then)}
}

// diskSomewhere puts the disk on a machine that is up: a disk lives on one machine.
func (w *world) diskSomewhere(j *job) error {
	var machine string
	if err := w.db.QueryRow(`SELECT name FROM machines WHERE up ORDER BY name LIMIT 1`).Scan(&machine); err != nil {
		return duework.Away(300*time.Millisecond, "no machine")
	}
	return w.make(j.ProjectID, "newdisk", j.Data["disk"], machine)
}

func (w *world) createSteps() []duework.Step {
	names := duework.Step{Name: "names", Do: w.call("names", false, func(j *job) error {
		j.Data = map[string]string{"disk": fmt.Sprintf("disk-%d", time.Now().UnixNano())}
		return nil
	}, nil), Undo: w.call("names", true, nil, nil)}
	disk := duework.Step{Name: "disk", Do: w.call("disk", false, w.diskSomewhere, nil), Undo: w.call("disk", true, nil, w.dropped("newdisk"))}
	database := duework.Step{Name: "database", Do: w.call("database", false, func(j *job) error {
		if w.up(w.diskMachine(j.ProjectID, "newdisk")) {
			return nil
		}
		// nothing of the customer is on it yet: again on another machine
		if err := w.drop(j.ProjectID, "newdisk"); err != nil {
			return err
		}
		return w.diskSomewhere(j)
	}, func(j *job) error { return w.make(j.ProjectID, "database", "new", "") }), Undo: w.call("database", true, nil, w.dropped("database"))}
	return []duework.Step{names, w.plain("vault", "secret"), disk, database}
}

func (w *world) restoreSteps() []duework.Step {
	return []duework.Step{
		{Name: "newcopy", Do: w.call("newcopy", false, nil, func(j *job) error { return w.make(j.ProjectID, "copy", "c", "m2") }), Undo: w.call("newcopy", true, nil, w.dropped("copy"))},
		{Name: "swap", Do: w.call("swap", false, nil, func(j *job) error { return w.make(j.ProjectID, "serves", "copy", "") }),
			Undo: w.call("swap", true, w.reaches("newdisk", "the old database's machine is away"), w.dropped("serves"))},
	}
}

// guarded puts the places where a server dies around every step of every route, so a step added to a list has them too.
func (w *world) guarded() map[string]duework.Route {
	routes := w.routes()
	for _, route := range routes {
		for i, step := range route.Steps {
			route.Steps[i].Do, route.Steps[i].Undo = w.around(step.Name, step.Do), w.around("undo-"+step.Name, step.Undo)
			route.Steps[i].Save = w.savedAt(step)
		}
	}
	return routes
}

func (w *world) around(tag string, do func(context.Context, *job) error) func(context.Context, *job) error {
	return func(ctx context.Context, j *job) error {
		w.at(j.ProjectID, tag, "before")
		if do != nil {
			if err := do(ctx, j); err != nil {
				return err
			}
		}
		w.at(j.ProjectID, tag, "after")
		return nil
	}
}

func (w *world) savedAt(step duework.Step) func(context.Context, *sql.Tx, *job) error {
	return func(ctx context.Context, tx *sql.Tx, j *job) error {
		if step.Save != nil {
			if err := step.Save(ctx, tx, j); err != nil {
				return err
			}
		}
		w.at(j.ProjectID, step.Name, "saving")
		return nil
	}
}

// probe is a route of other customers: when it is done, servers have looked at the table since it was asked for.
var probe = duework.Route{Name: "probe", GoesOn: true, Steps: []duework.Step{{Name: "probe"}}}

func (w *world) runner(store *postgres.Store) *duework.Runner {
	routes := w.guarded()
	routes["probe"] = probe
	return &duework.Runner{Store: store, Routes: routes,
		Rest: 500 * time.Millisecond, Ours: []func(context.Context) error{w.cluster},
		Lock: func(ctx context.Context, project string) (func(), func(context.Context) bool, bool, error) {
			if os.Getenv("NOLOCK") != "" {
				return func() {}, always, false, nil
			}
			conn, err := w.db.Conn(ctx)
			if err != nil {
				return nil, nil, false, err
			}
			var got bool
			if err := conn.QueryRowContext(ctx, `SELECT pg_try_advisory_lock(hashtext($1))`, project).Scan(&got); err != nil || !got {
				_ = conn.Close()
				return nil, nil, !got, err
			}
			return func() {
				_, _ = conn.ExecContext(context.Background(), `SELECT pg_advisory_unlock(hashtext($1))`, project)
				_ = conn.Close()
			}, func(ctx context.Context) bool { return conn.PingContext(ctx) == nil }, false, nil
		},
		Suspended: func(ctx context.Context, org string) (stopped bool, err error) {
			err = w.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM stopped WHERE org = $1)`, org).Scan(&stopped)
			return stopped, err
		}}
}

func (w *world) lane(store *postgres.Store, places, perOrg int) *duework.Dispatcher {
	hold := longLease
	if short, err := time.ParseDuration(os.Getenv("LEASE")); err == nil {
		hold = short
	}
	return duework.NewRouteDispatcher(duework.Config{Owner: w.server, Lease: hold, Concurrency: places, Limit: places}, w.runner(store), storage.RouteClaim{PerOrg: perOrg, SecondDeath: time.Second, ThirdDeath: 5 * time.Second}, w.witness())
}

func openWorld(dsn, server string) (*world, *postgres.Store) {
	store, err := postgres.NewWithMaxConns(dsn, 6)
	if err != nil {
		log.Fatal(err)
	}
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		log.Fatal(err)
	}
	db.SetMaxOpenConns(12)
	return &world{db: db, server: server}, store
}

// TestMain: with SERVER set this binary is a server process, not a test.
func TestMain(m *testing.M) {
	if os.Getenv("SERVER") != "" {
		serve()
		return
	}
	code := m.Run()
	pgstore.Shutdown()
	os.Exit(code)
}

func serve() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM)
	defer stop()
	w, store := openWorld(os.Getenv("DSN"), os.Getenv("SERVER"))
	w.kill, w.fail = os.Getenv("KILL"), os.Getenv("FAIL")
	w.slow, _ = time.ParseDuration(os.Getenv("SLOW"))
	places, perOrg := 8, 5
	if n, err := strconv.Atoi(os.Getenv("PLACES")); err == nil {
		places = n
	}
	lane := w.lane(store, places, perOrg)
	poll, err := time.ParseDuration(os.Getenv("POLL"))
	if err != nil {
		poll = 100 * time.Millisecond
	}
	fmt.Println("up")
	lane.Run(ctx, poll)
}

// server is a process of its own, so it can be killed or stand still.
type server struct {
	cmd    *exec.Cmd
	log    string
	exited chan struct{}
}

func start(t *testing.T, dsn, name string, env ...string) *server {
	t.Helper()
	cmd := exec.Command(os.Args[0])
	cmd.Env = append(os.Environ(), append([]string{"SERVER=" + name, "DSN=" + dsn}, env...)...)
	s := &server{cmd: cmd, log: filepath.Join(t.TempDir(), name+".log")}
	out, err := os.Create(s.log)
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stderr = out
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	_ = out.Close()
	exited := make(chan struct{})
	s.exited = exited
	go func() { _ = cmd.Wait(); close(exited) }()
	t.Cleanup(func() { _ = cmd.Process.Signal(syscall.SIGCONT); _ = cmd.Process.Kill(); <-exited })
	return s
}

func (s *server) signal(sig syscall.Signal) { _ = s.cmd.Process.Signal(sig) }

func (s *server) runs() bool {
	select {
	case <-s.exited:
		return false
	default:
		return true
	}
}

func (s *server) said(text string) bool {
	b, _ := os.ReadFile(s.log)
	return strings.Contains(string(b), text)
}

// fileWitness is the number outside the database; in the product an object in Kubernetes, or a file on a single host.
type fileWitness string

func (f fileWitness) Seen(context.Context) (n int64, err error) {
	b, err := os.ReadFile(string(f))
	if os.IsNotExist(err) {
		return duework.WitnessMissing, nil
	}
	if err == nil {
		n, err = strconv.ParseInt(string(b), 10, 64)
	}
	return n, err
}

func (f fileWitness) Raise(_ context.Context, n int64) error {
	guard, err := os.OpenFile(string(f)+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer guard.Close()
	if err := syscall.Flock(int(guard.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	if seen, err := f.Seen(context.Background()); err != nil || seen >= n {
		return err
	}
	next := fmt.Sprintf("%s.%d", f, os.Getpid())
	if err := os.WriteFile(next, []byte(strconv.FormatInt(n, 10)), 0o600); err != nil {
		return err
	}
	return os.Rename(next, string(f))
}

func always(context.Context) bool { return true }

// pretend is the cluster behind a real connection: 503 while it is away, and once for every step when blips is set.
type pretend struct {
	once  sync.Once
	srv   *httptest.Server
	blips bool
	met   sync.Map
	// forgets names a step whose builder made a client of its own.
	forgets string
}

func (w *world) cluster(ctx context.Context) error { return w.asks(ctx, "") }

func (w *world) asks(ctx context.Context, who string) error {
	p := &w.pretend
	p.once.Do(func() {
		p.srv = httptest.NewServer(http.HandlerFunc(func(out http.ResponseWriter, r *http.Request) {
			var away bool
			_ = w.db.QueryRow(`SELECT EXISTS (SELECT 1 FROM machines WHERE name = 'cluster' AND NOT up)`).Scan(&away)
			if p.blips && r.URL.Path != "/" {
				_, before := p.met.LoadOrStore(r.URL.Path, true)
				away = away || !before
			}
			if away {
				out.WriteHeader(http.StatusServiceUnavailable)
			}
		}))
	})
	client := &http.Client{Transport: ours.Transport("the cluster", http.DefaultTransport)}
	if p.forgets != "" && strings.HasSuffix(who, "/"+p.forgets) {
		client = http.DefaultClient
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.srv.URL+"/"+who, nil)
	if err != nil {
		return err
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return errors.New("the cluster does not answer")
	}
	return nil
}

type noWitness struct{}

func (noWitness) Seen(context.Context) (int64, error) { return 0, nil }
func (noWitness) Raise(context.Context, int64) error  { return nil }

func (w *world) witness() duework.Witness {
	if name := os.Getenv("WITNESS"); name != "" {
		return fileWitness(name)
	}
	return noWitness{}
}

// own is a runner with routes of the test, and nobody else who could hold the project.
func (r *rig) own(routes map[string]duework.Route) *duework.Runner {
	runner := r.runner(r.store)
	runner.Lock = func(context.Context, string) (func(), func(context.Context) bool, bool, error) {
		return func() {}, always, false, nil
	}
	runner.Routes = maps.Clone(routes)
	runner.Routes["probe"] = probe
	return runner
}

// server is one of this process, with the product's numbers: 8 places, 5 for each organization.
func (r *rig) server(name string, runner *duework.Runner, note duework.Witness) *duework.Dispatcher {
	return r.serverWith(name, longLease, runner, note)
}

func (r *rig) serverWith(name string, hold time.Duration, runner *duework.Runner, note duework.Witness) *duework.Dispatcher {
	return duework.NewRouteDispatcher(duework.Config{Owner: name, Lease: hold, Concurrency: 8, Limit: 8}, runner,
		storage.RouteClaim{PerOrg: 5, SecondDeath: time.Second, ThirdDeath: 5 * time.Second}, note)
}

// run starts servers and returns their stop.
func run(ds ...*duework.Dispatcher) func() {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{}, len(ds))
	for _, d := range ds {
		go func() { d.Run(ctx, 50*time.Millisecond); done <- struct{}{} }()
	}
	return func() {
		cancel()
		for range ds {
			<-done
		}
	}
}

type rig struct {
	*world
	t     *testing.T
	store *postgres.Store
	dsn   string
	// probes counts the jobs of looked.
	probes int
}

func newRig(t *testing.T) *rig {
	t.Helper()
	t.Parallel()
	store, dsn := pgstore.NewWithURL(t)
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	db.SetMaxOpenConns(10)
	w := &world{db: db, server: "test"}
	w.must(worldSQL)
	return &rig{world: w, t: t, store: store, dsn: dsn}
}

func (r *rig) tx(work func(tx *sql.Tx) error) error {
	tx, err := r.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := work(tx); err != nil {
		return err
	}
	return tx.Commit()
}

// replacedBy lists the open routes a click takes the place of.
func replacedBy(route string) []string {
	return map[string][]string{"delete": {"*"}, "pause": {"resume"}, "resume": {"pause"}}[route]
}

// click is a customer's: the job and the project's status in one transaction.
func (r *rig) click(route, project, org string) error {
	return r.tx(func(tx *sql.Tx) error {
		job := storage.RouteJob{ProjectID: project, OrgID: org, Route: route, Steps: r.routes()[route].Names()}
		if _, err := postgres.StartRouteTx(context.Background(), tx, job, replacedBy(route)...); err != nil {
			return err
		}
		return setStatus(context.Background(), tx, project, strings.ToUpper(route)+"_ASKED", "")
	})
}

func (r *rig) mustClick(route, project, org string) {
	r.t.Helper()
	if err := r.click(route, project, org); err != nil {
		r.t.Fatalf("%s of %s: %v", route, project, err)
	}
}

// order saves a job with steps and data of the test's own.
func (r *rig) order(route, p, org string, data map[string]string, steps []string, replaces ...string) error {
	return r.tx(func(tx *sql.Tx) error {
		_, err := postgres.StartRouteTx(context.Background(), tx, storage.RouteJob{ProjectID: p, OrgID: org, Route: route, Steps: steps, Data: data}, replaces...)
		return err
	})
}

func (r *rig) put(p, org, route string, data map[string]string, steps ...string) {
	r.t.Helper()
	if err := r.order(route, p, org, data, steps); err != nil {
		r.t.Fatalf("%s of %s: %v", route, p, err)
	}
}

func (r *rig) ask(q string, args ...any) (s string) {
	_ = r.db.QueryRow(q, args...).Scan(&s)
	return s
}
func (r *rig) status(p string) string {
	return r.ask(`SELECT status FROM status WHERE project = $1`, p)
}
func (r *rig) row(p string) string {
	return r.ask(`SELECT route || ' done=' || array_to_string(done, ',') || ' undoing=' || undoing || ' failures=' || failures || ' note=' || last_error FROM due_work WHERE kind = 'project' AND project_id = $1`, p)
}
func (r *rig) things(p string) string {
	return r.ask(`SELECT string_agg(thing || ':' || n, ' ' ORDER BY thing) FROM (SELECT thing, count(*) n FROM world WHERE project = $1 GROUP BY thing) x`, p)
}

func (r *rig) wait(p, status string) {
	r.t.Helper()
	for end := time.Now().Add(patience); r.status(p) != status; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(end) {
			r.t.Fatalf("%s is %q, want %s; job: %q; world: %s", p, r.status(p), status, r.row(p), r.things(p))
		}
	}
}

// gone waits until the project has no job.
func (r *rig) gone(p string) {
	r.t.Helper()
	until(r.t, "the job of "+p+" is done", func() bool { return r.row(p) == "" })
}

// looked returns after servers have looked at the table three times more: what they have not begun by then they leave alone.
func (r *rig) looked() {
	r.t.Helper()
	for range 3 {
		r.probes++
		p := fmt.Sprint("probe", r.probes)
		r.put(p, p, "probe", nil, "probe")
		r.gone(p)
	}
}

func until(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(patience); !ok(); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("not in %v: %s", patience, what)
		}
	}
}

func (r *rig) want(p, things string) {
	r.t.Helper()
	if got := r.things(p); got != things {
		r.t.Errorf("%s has %q, want %q", p, got, things)
	}
	if row := r.row(p); row != "" {
		r.t.Errorf("the job is still there: %s", row)
	}
}

const (
	// readyThings is what a create makes, standing what ready makes at once.
	readyThings = "database:1 newdisk:1 port:2 secret:2"
	standing    = "database:1 newdisk:1 port:1 secret:1"
)

func (r *rig) ready(p string) {
	r.t.Helper()
	for _, thing := range [][3]string{{"newdisk", "d", "m1"}, {"database", "new", ""}, {"secret", "a", ""}, {"port", "a", ""}} {
		if err := r.make(p, thing[0], thing[1], thing[2]); err != nil {
			r.t.Fatal(err)
		}
	}
	r.must(`INSERT INTO status VALUES ($1, 'READY')`, p)
}

// before makes the world a route starts from; a route nobody named here starts from a running project.
func (r *rig) before(route string) {
	if route == "create" {
		return
	}
	r.ready("p")
	if route == "resume" {
		r.must(`DELETE FROM world WHERE thing IN ('database', 'port')`)
	}
}
