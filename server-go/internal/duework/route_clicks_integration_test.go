//go:build integration

package duework_test

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/duework"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/storage/postgres"
)

func TestADeleteTakesOverFromAnyOtherRoute(t *testing.T) {
	for how, at := range map[string]struct {
		env  []string
		note string
	}{
		"running": {[]string{"SLOW=10m", "SLOWSTEP=open"}, "database"}, // a step only the create has
		"undoing": {[]string{"SLOW=10m", "SLOWSTEP=undo-disk", "FAIL=open:99:error"}, "undoing=true"},
		"waiting": {nil, "suspended"},
	} {
		t.Run(how, func(t *testing.T) {
			r := newRig(t)
			r.mustClick("create", "p", "o")
			if how == "waiting" {
				r.must(`INSERT INTO stopped VALUES ('o')`)
			}
			env := append([]string{"LEASE=" + shortLease.String()}, at.env...)
			start(t, r.dsn, "a", env...)
			start(t, r.dsn, "b", env...)
			until(t, "the create is "+how, func() bool {
				return strings.Contains(r.row("p"), at.note) && (how != "running" || r.portIsHalfOpen("p"))
			})
			if err := r.click("pause", "p", "o"); !errors.Is(err, postgres.ErrRouteBusy) {
				t.Errorf("a pause beside it: %v", err)
			}
			r.mustClick("delete", "p", "o")
			if err := r.click("create", "p", "o"); !errors.Is(err, postgres.ErrRouteBusy) {
				t.Errorf("a create after the delete: %v", err)
			}
			r.wait("p", "GONE")
			r.looked()
			r.want("p", "")
			if o := r.overlaps(); o != "0" {
				t.Errorf("%s steps of the two routes at the same time", o)
			}
		})
	}
}

// portIsHalfOpen says that the create is in the middle of its last step.
func (r *rig) portIsHalfOpen(p string) bool {
	return r.things(p) == "database:1 newdisk:1 port:1 secret:2"
}

func TestTwentyClicksAtOnceAreOneJob(t *testing.T) {
	r := newRig(t)
	start(t, r.dsn, "a", "SLOW=10m", "SLOWSTEP=open")
	for round := range 5 {
		p := fmt.Sprint("p", round)
		var all sync.WaitGroup
		for range 20 {
			all.Add(1)
			go func() {
				defer all.Done()
				if err := r.click("create", p, "o"); err != nil {
					t.Errorf("the same click again: %v", err)
				}
			}()
		}
		all.Wait()
		until(t, "the job is at its last step", func() bool { return r.ask(`SELECT count(*) FROM calls WHERE project = $1 AND step = 'open'`, p) != "0" })
		if n := r.ask(`SELECT count(*) FROM calls WHERE project = $1`, p); n != "5" {
			t.Errorf("twenty clicks: %s step runs, want 5", n)
		}
	}
}

// The same order twice is one job; another backup, or an order while the first is being undone, is refused and not swallowed.
func TestAnotherOrderOfTheSameRouteIsRefused(t *testing.T) {
	r := newRig(t)
	steps := r.routes()["restore"].Names()
	order := func(backup string) error {
		return r.order("restore", "p", "o", map[string]string{"backup": backup}, steps)
	}
	if err := order("monday"); err != nil {
		t.Fatal(err)
	}
	r.must(`UPDATE due_work SET data = data || '{"disk":"made up"}'`)
	if err := order("monday"); err != nil {
		t.Errorf("the same order again: %v", err)
	}
	if err := order("sunday"); !errors.Is(err, postgres.ErrRouteBusy) {
		t.Errorf("another backup: %v, the job restores %s", err, r.ask(`SELECT data->>'backup' FROM due_work`))
	}
	r.must(`UPDATE due_work SET undoing = true`)
	if err := order("monday"); !errors.Is(err, postgres.ErrRouteBusy) {
		t.Errorf("an order while it is undone: %v", err)
	}
}

// Two clicks: pause then resume and it runs; resume then pause and it is paused. The machine is away, so the first waits.
func TestAPauseAndAResumeReplaceEachOther(t *testing.T) {
	for _, c := range [][3]string{{"pause", "resume", "READY"}, {"resume", "pause", "PAUSED"}} {
		t.Run(c[0]+"-first", func(t *testing.T) {
			r := newRig(t)
			start(t, r.dsn, "a")
			start(t, r.dsn, "b")
			r.ready("p")
			r.must(`UPDATE machines SET up = false WHERE name = 'm1'`)
			for _, click := range c[:2] {
				r.mustClick(click, "p", "o")
				until(t, click+" waits", func() bool {
					row := r.row("p")
					return strings.HasPrefix(row, click) && strings.Contains(row, "away")
				})
			}
			r.must(`UPDATE machines SET up = true`)
			r.wait("p", c[2])
			if row := r.row("p"); row != "" {
				t.Errorf("a job is left: %s", row)
			}
			if c[0] == "pause" {
				r.want("p", standing)
				if n := r.ask(`SELECT count(*) FROM calls WHERE step = 'stop'`); n != "0" {
					t.Error("the pause that was replaced stopped the database")
				}
			}
		})
	}
}

// A pause may take the place of an open resume and the reverse, and of nothing else: not of a delete, a restore or a create.
func TestAPauseOrResumeReplacesNothingElse(t *testing.T) {
	r := newRig(t)
	for _, open := range []string{"delete", "restore", "create"} {
		r.mustClick(open, open, "o")
		for _, late := range []string{"pause", "resume"} {
			if err := r.click(late, open, "o"); !errors.Is(err, postgres.ErrRouteBusy) || !strings.HasPrefix(r.row(open), open) {
				t.Errorf("%s took the open %s away: err %v, row now %q", late, open, err, r.row(open))
			}
		}
	}
}

// The machine is away and the customer pauses or deletes. From the first look at the job on nothing is open, also not in
// the moment when the machine is back.
func TestNothingIsOpenBeforeTheSavedJob(t *testing.T) {
	for route, end := range map[string]string{"pause": "PAUSED", "delete": "GONE"} {
		t.Run(route, func(t *testing.T) {
			r := newRig(t)
			r.ready("p")
			r.must(`UPDATE machines SET up = false WHERE name = 'm1'`)
			r.mustClick(route, "p", "o")
			start(t, r.dsn, "a", "SLOW=300ms")
			open := func() bool { return r.ask(`SELECT count(*) FROM world WHERE project = 'p' AND thing = 'port'`) != "0" }
			until(t, "it waits for the machine", func() bool { return strings.Contains(r.row("p"), "away") })
			if r.status("p") == end {
				t.Error("counted as done while the machine is away")
			}
			r.must(`UPDATE machines SET up = true`)
			until(t, "it ends", func() bool {
				if open() {
					t.Fatalf("open before the %s is done: %s", route, r.row("p"))
				}
				return r.status("p") == end
			})
		})
	}
}

// A customer takes a delete back while a server is at its first step, the closing, on purpose at each moment of it. Until the
// closing is saved the delete can be taken back: what the late server still does is done before the way back begins, which the
// click starts in the same transaction, so everything stands and is open. Afterwards it is too late.
func TestADeleteTakenBackInTheLastSecond(t *testing.T) {
	for at, c := range map[string]struct {
		step        int
		before      bool
		thingsThere string
		taken       bool
	}{
		"before it shuts the port":  {0, true, standing, true},
		"when the port is shut":     {0, false, "database:1 newdisk:1 secret:1", true},
		"when the closing is saved": {1, true, "database:1 newdisk:1 secret:1", false},
	} {
		t.Run(at, func(t *testing.T) {
			r := newRig(t)
			r.ready("p")
			reached, goOn := make(chan struct{}, 9), make(chan struct{})
			letGo := sync.OnceFunc(func() { close(goOn) })
			routes := r.guarded()
			routes["delete"].Steps[c.step].Do = heldAt(routes["delete"].Steps[c.step].Do, c.before, reached, goOn)
			a, b := r.runner(r.store), r.runner(r.store)
			for _, runner := range []*duework.Runner{a, b} {
				runner.Routes["delete"] = routes["delete"]
			}
			stop := run(r.server("a", a, noWitness{}), r.server("b", b, noWitness{}))
			defer func() { letGo(); stop() }()
			r.mustClick("delete", "p", "o")
			<-reached
			if got := r.things("p"); got != c.thingsThere {
				t.Fatalf("the server is not where it should be: %s", got)
			}
			if taken := r.takeBack("p", "o"); taken != c.taken {
				t.Fatalf("taken back: %v", taken)
			}
			if !c.taken {
				letGo()
				r.wait("p", "GONE")
				r.want("p", "")
				return
			}
			until(t, "the way back has met the late server", func() bool {
				return strings.Contains(r.row("p"), "another change of this project") || r.row("p") == ""
			})
			letGo()
			r.gone("p")
			r.looked()
			r.want("p", standing)
		})
	}
}

// heldAt stops a server before or after the work of a step until it may go on.
func heldAt(do func(context.Context, *job) error, before bool, reached chan<- struct{}, goOn <-chan struct{}) func(context.Context, *job) error {
	hold := func() { reached <- struct{}{}; <-goOn }
	return func(ctx context.Context, j *job) error {
		if before {
			hold()
			return do(ctx, j)
		}
		err := do(ctx, j)
		hold()
		return err
	}
}

// takeBack is the customer's click: the delete goes and the way back starts, in one transaction.
func (r *rig) takeBack(p, org string) (taken bool) {
	r.t.Helper()
	if err := r.tx(func(tx *sql.Tx) (err error) {
		ctx := context.Background()
		if taken, err = postgres.TakeBackRouteTx(ctx, tx, p, "delete", "close"); err != nil || !taken {
			return err
		}
		if _, err := postgres.StartRouteTx(ctx, tx, storage.RouteJob{ProjectID: p, OrgID: org, Route: "resume", Steps: r.routes()["resume"].Names()}); err != nil {
			return err
		}
		return setStatus(ctx, tx, p, "RESUME_ASKED", "")
	}); err != nil {
		r.t.Fatal(err)
	}
	return taken
}

// A customer clicks delete, then changes the choice of the backups, then "now", twenty times at once, while servers work.
func TestAnOpenDeleteIsChangedUntilItsLastSecond(t *testing.T) {
	r := newRig(t)
	var kept, dropped atomic.Int32
	goOn := make(chan struct{})
	steps := []string{"close", "wait", "no_return", "backups", "remove"}
	wait := duework.Step{Name: "wait", Do: func(_ context.Context, j *job) error {
		if j.Data["now"] == "yes" {
			return nil
		}
		return duework.Sleep(7*24*time.Hour, "until its day")
	}}
	backups := duework.Step{Name: "backups", Limit: time.Hour, Still: time.Hour, Do: func(_ context.Context, j *job) error {
		if j.Data["backups"] == "keep" {
			kept.Add(1)
		} else {
			dropped.Add(1)
		}
		<-goOn
		return nil
	}}
	routes := map[string]duework.Route{"delete": {Name: "delete", Steps: []duework.Step{{Name: "close"}, wait, {Name: "no_return"}, backups, {Name: "remove"}}}}
	defer run(r.server("a", r.own(routes), noWitness{}), r.server("b", r.own(routes), noWitness{}))()
	click := func(data map[string]string) error { return r.deleteOrChange(steps, data) }

	asleep := func() bool {
		return r.ask(`SELECT count(*) FROM due_work WHERE project_id = 'p' AND lease_owner IS NULL AND due_at > clock_timestamp() + interval '6 days'`) == "1"
	}
	if err := click(map[string]string{"backups": "drop"}); err != nil {
		t.Fatal(err)
	}
	until(t, "it sleeps", asleep)
	if err := click(map[string]string{"backups": "keep"}); err != nil {
		t.Fatalf("the other choice is refused: %v", err)
	}
	until(t, "it sleeps again", asleep)
	twentyAtOnce(t, func() error { return click(map[string]string{"now": "yes"}) })
	until(t, "the backups' step", func() bool { return kept.Load()+dropped.Load() > 0 })
	if err := click(map[string]string{"backups": "drop"}); !errors.Is(err, postgres.ErrRouteBusy) {
		t.Errorf("after the step without return the choice is still taken: %v", err)
	}
	close(goOn)
	r.gone("p")
	if dropped.Load() != 0 || kept.Load() != 1 {
		t.Errorf("kept %d, dropped %d", kept.Load(), dropped.Load())
	}
}

// deleteOrChange is the click: a new delete, or another choice for the one that is open.
func (r *rig) deleteOrChange(steps []string, data map[string]string) error {
	return r.tx(func(tx *sql.Tx) error {
		_, err := postgres.StartRouteTx(context.Background(), tx, storage.RouteJob{ProjectID: "p", OrgID: "o", Route: "delete", Steps: steps, Data: data}, "*")
		if !errors.Is(err, postgres.ErrRouteBusy) {
			return err
		}
		if ok, changeErr := postgres.ChangeRouteTx(context.Background(), tx, "p", "delete", "no_return", data); changeErr != nil || ok {
			return changeErr
		}
		return err
	})
}

// twentyAtOnce: each click works, or is told that another one is under way.
func twentyAtOnce(t *testing.T, click func() error) {
	t.Helper()
	var all sync.WaitGroup
	for range 20 {
		all.Add(1)
		go func() {
			defer all.Done()
			if err := click(); err != nil && !errors.Is(err, postgres.ErrRouteBusy) {
				t.Errorf("one of twenty clicks: %v", err)
			}
		}()
	}
	all.Wait()
}

// awayStore is our database as one server sees it: while it is away nothing of that server arrives, and what was on its way
// arrives late.
type awayStore struct {
	storage.RouteStore
	away atomic.Bool
	back chan struct{}
}

func (s *awayStore) late() {
	if s.away.Load() {
		<-s.back
	}
}

func (s *awayStore) SaveRoute(ctx context.Context, job storage.RouteJob, work func(*sql.Tx) error) (bool, error) {
	s.late()
	return s.RouteStore.SaveRoute(context.WithoutCancel(ctx), job, work)
}

func (s *awayStore) PutBackRoute(ctx context.Context, job storage.RouteJob, in time.Duration, note string) (bool, error) {
	s.late()
	return s.RouteStore.PutBackRoute(context.WithoutCancel(ctx), job, in, note)
}

func (s *awayStore) ClaimRoutes(ctx context.Context, claim storage.RouteClaim) ([]storage.RouteJob, error) {
	if s.away.Load() {
		return nil, driver.ErrBadConn
	}
	return s.RouteStore.ClaimRoutes(ctx, claim)
}

func (s *awayStore) ExtendRoute(ctx context.Context, job storage.RouteJob, lease time.Duration) (bool, error) {
	if s.away.Load() {
		return false, driver.ErrBadConn
	}
	return s.RouteStore.ExtendRoute(ctx, job, lease)
}

// A server cannot reach our database for longer than its lease, and meanwhile the customer says "delete now" and changes the
// backups. When it comes back, neither its late save of a step nor its late "asleep for seven days" may undo that, with or
// without another server that has taken the job in between.
func TestAServerBackFromAnOutageDoesNotUndoTheCustomersChoice(t *testing.T) {
	for _, at := range []string{"close", "wait"} {
		for _, other := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/another server=%v", at, other), func(t *testing.T) { backFromAnOutage(t, at, other) })
		}
	}
}

func backFromAnOutage(t *testing.T, at string, other bool) {
	t.Helper()
	r := newRig(t)
	store := &awayStore{RouteStore: r.store, back: make(chan struct{})}
	comesBack := sync.OnceFunc(func() { store.away.Store(false); close(store.back) })
	kept := make(chan string, 9)
	var cut sync.Once // one outage: the step runs again after it
	reached := func(step string) {
		if step == at {
			cut.Do(func() { store.away.Store(true) })
		}
	}
	routes := func(reached func(step string)) map[string]duework.Route {
		return map[string]duework.Route{"delete": {Name: "delete", Steps: []duework.Step{
			{Name: "close", Do: func(context.Context, *job) error { reached("close"); return nil }},
			{Name: "wait", Do: func(_ context.Context, j *job) error {
				reached("wait")
				if j.Data["now"] == "yes" {
					return nil
				}
				return duework.Sleep(7*24*time.Hour, "until its day")
			}},
			{Name: "remove", Do: func(_ context.Context, j *job) error { kept <- j.Data["backups"]; return nil }},
		}}}
	}
	steps := []string{"close", "wait", "remove"}
	if err := r.deleteOrChange(steps, map[string]string{"backups": "drop"}); err != nil {
		t.Fatal(err)
	}
	first := r.own(routes(reached))
	first.Store = store
	stop := run(r.serverWith("a", shortLease, first, noWitness{}))
	defer func() { comesBack(); stop() }()
	until(t, "the lease of the server that is cut off has run out", func() bool {
		return store.away.Load() && r.ask(`SELECT count(*) FROM due_work WHERE lease_expires_at < clock_timestamp()`) == "1"
	})
	if other {
		defer run(r.serverWith("b", shortLease, r.own(routes(func(string) {})), noWitness{}))()
		until(t, "another server put it to sleep", func() bool { return r.ask(`SELECT count(*) FROM due_work WHERE lease_owner IS NULL`) == "1" })
	}
	if err := r.deleteOrChange(steps, map[string]string{"now": "yes", "backups": "keep"}); err != nil {
		t.Fatal(err)
	}
	comesBack()
	r.gone("p")
	if got := <-kept; got != "keep" {
		t.Errorf("the backups: %s", got)
	}
}
