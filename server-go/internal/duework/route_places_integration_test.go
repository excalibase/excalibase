//go:build integration

package duework_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/duework"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// silent is work that gets no answer until the test lets it go, or until its step is ended after 20 s.
type silent struct {
	begun, ended atomic.Int32
	letGo        chan struct{}
}

func newSilent() *silent { return &silent{letGo: make(chan struct{})} }

func (s *silent) hang(ctx context.Context, _ *job) error {
	s.begun.Add(1)
	defer s.ended.Add(1)
	select {
	case <-ctx.Done():
	case <-s.letGo:
	}
	return errors.New("no answer")
}

// beside runs a healthy customer's job and says how many of the silent ones had to end before it was done.
func (s *silent) beside(r *rig, p, route, step string) int32 {
	r.t.Helper()
	before := s.ended.Load()
	r.put(p, p, route, nil, step)
	r.gone(p)
	return s.ended.Load() - before
}

func TestOneCustomerWithFiftyJobsBesideAnotherWithOne(t *testing.T) {
	r := newRig(t)
	for i := range 50 {
		r.mustClick("create", fmt.Sprint("big", i), "big")
	}
	start(t, r.dsn, "a", "SLOW=100ms")
	start(t, r.dsn, "b", "SLOW=100ms")
	until(t, "the big customer's jobs run", func() bool { return r.ask(`SELECT count(*) >= 10 FROM calls`) == "true" })
	r.mustClick("create", "small", "small")
	r.wait("small", "READY")
	if left, _ := strconv.Atoi(r.ask(`SELECT count(*) FROM due_work`)); left < 20 {
		t.Errorf("the small customer's one job waited until only %d of 50 were left", left)
	}
	for i := range 50 {
		r.wait(fmt.Sprint("big", i), "READY")
	}
	most := r.ask(`SELECT max(n) FROM (SELECT count(DISTINCT b.project) n FROM calls a JOIN calls b ON b.project LIKE 'big%' AND b.at <= a.at AND b.ended > a.at WHERE a.project LIKE 'big%' GROUP BY a.id) x`)
	if n, err := strconv.Atoi(most); err != nil || n > 5 {
		t.Errorf("the big customer had %s places over all servers, want at most 5", most)
	}
}

// One customer pauses 50 projects and nothing answers. Another customer's job gets a turn while they hang, whether their
// step is a closing, which does not wait for the customer's five places, or any other.
func TestTheJobsOfOneCustomerHoldNobodyUp(t *testing.T) {
	for _, first := range []string{"work", "close"} {
		t.Run(first, func(t *testing.T) {
			r := newRig(t)
			away := newSilent()
			routes := map[string]duework.Route{"pause": {Name: "pause", Steps: []duework.Step{{Name: first, Do: away.hang}, {Name: "off"}}}, "create": {Name: "create", Steps: []duework.Step{{Name: "make"}}}}
			for i := range 50 {
				r.put(fmt.Sprint("b", i), "big", "pause", nil, first, "off")
			}
			defer run(r.server("s1", r.own(routes), noWitness{}), r.server("s2", r.own(routes), noWitness{}))()
			defer close(away.letGo)
			until(t, "the big customer's jobs hang", func() bool { return away.begun.Load() >= 2 })
			r.looked()
			if n := away.begun.Load() - away.ended.Load(); n > 5 {
				t.Errorf("one customer holds %d places", n)
			}
			if n := away.beside(r, "well", "create", "make"); n != 0 {
				t.Errorf("the other customer waited until %d of them had ended", n)
			}
		})
	}
}

// A hundred and twenty customers pause one project each and no closing gets an answer. A healthy customer finds a place at
// once, in the first round and when they are tried again.
func TestTheClosingsOfManyCustomersLeaveRoom(t *testing.T) {
	r := newRig(t)
	away := newSilent()
	routes := map[string]duework.Route{"pause": {Name: "pause", Steps: []duework.Step{{Name: storage.CloseStep, Do: away.hang}}}, "create": {Name: "create", Steps: []duework.Step{{Name: "make"}}}}
	for i := range 120 {
		r.put(fmt.Sprint("h", i), fmt.Sprint("silent", i), "pause", nil, storage.CloseStep)
	}
	defer run(r.server("s1", r.own(routes), noWitness{}), r.server("s2", r.own(routes), noWitness{}))()
	defer close(away.letGo)
	for round := range 3 {
		hang := int32(8 * (round + 1))
		until(t, "the closings have every place they may have", func() bool { return away.begun.Load() >= hang })
		if n := away.beside(r, fmt.Sprint("well", round), "create", "make"); n != 0 {
			t.Errorf("round %d: the healthy one waited until %d closings had ended", round, n)
		}
		if n := away.begun.Load() - away.ended.Load(); n > 8 {
			t.Errorf("round %d: closings have %d of the 16 places", round, n)
		}
		for range 8 {
			away.letGo <- struct{}{}
		}
	}
}

func hangs(ctx context.Context, _ *job) error { <-ctx.Done(); return ctx.Err() }

// Far more customers than two servers have places, on three kinds of work, hang because a service of ours is away (in the
// list of the runner, or one nobody listed). A healthy customer waits at most one round for each kind, then never again.
func TestTheFirstRoundDoesNotGrowWithTheCustomers(t *testing.T) {
	for _, listed := range []bool{true, false} {
		t.Run(fmt.Sprintf("listed=%v", listed), func(t *testing.T) { healthyBesideHanging(t, listed) })
	}
}

// healthyBesideHanging: listed says that the service the jobs hang in is one the queue asks after.
func healthyBesideHanging(t *testing.T, listed bool) {
	t.Helper()
	r := newRig(t)
	var begun atomic.Int32
	backup := duework.Step{Name: "backup", Limit: time.Second, Do: func(ctx context.Context, j *job) error { begun.Add(1); return hangs(ctx, j) }}
	routes := map[string]duework.Route{"resume": {Name: "resume", Steps: []duework.Step{{Name: "start"}}}}
	for _, kind := range []string{"pause", "delete", "restore"} {
		routes[kind] = duework.Route{Name: kind, Steps: []duework.Step{backup}}
		for i := range 150 {
			r.put(fmt.Sprint(kind, i), fmt.Sprint(kind, "org", i), kind, nil, "backup")
		}
	}
	ours := func(context.Context) error {
		if listed {
			return errors.New("the object storage does not answer")
		}
		return nil
	}
	server := func(name string) *duework.Dispatcher {
		runner := r.own(routes)
		runner.Ours = []func(context.Context) error{ours}
		return r.server(name, runner, noWitness{})
	}
	defer run(server("s1"), server("s2"))()
	until(t, "every place is taken", func() bool { return begun.Load() >= 16 })
	for round := range 4 {
		p, before := fmt.Sprint("well", round), begun.Load()
		r.put(p, p, "resume", nil, "start")
		r.gone(p)
		// 16 places: three kinds and the round that was running; later only the half that these jobs may have
		most := int32(16)
		if round == 0 {
			most = 4 * 16
		}
		if n := begun.Load() - before; n > most {
			t.Fatalf("round %d: %d of 450 jobs that hang went before the healthy one, at most %d may", round, n, most)
		}
	}
}

// One customer whose own jobs hang must not put everybody's jobs of that kind into the few places.
func TestOneCustomersHangingJobsSlowNobodysKind(t *testing.T) {
	r := newRig(t)
	away := newSilent()
	routes := map[string]duework.Route{"pause": {Name: "pause", Steps: []duework.Step{{Name: "backup", Do: func(ctx context.Context, j *job) error {
		if j.OrgID == "bad" {
			return away.hang(ctx, j)
		}
		return nil
	}}}}}
	for i := range 40 {
		r.put(fmt.Sprint("bad", i), "bad", "pause", nil, "backup")
	}
	r.must(`UPDATE due_work SET hung = TRUE, updated_at = clock_timestamp()`)
	defer run(r.server("s1", r.own(routes), noWitness{}))()
	defer close(away.letGo)
	until(t, "they hang", func() bool { return away.begun.Load() >= 4 })
	for i := range 5 {
		if n := away.beside(r, fmt.Sprint("well", i), "pause", "backup"); n != 0 {
			t.Errorf("a healthy pause waited until %d of them had ended", n)
		}
	}
}

// The step does not even listen to its context: it is left behind, counted as a failure, and the others get its place.
func TestAStepThatDoesNotListen(t *testing.T) {
	r := newRig(t)
	stuck := make(chan struct{})
	var left sync.WaitGroup
	var begun sync.Map
	work := duework.Step{Name: "work", Limit: time.Second, Do: func(_ context.Context, j *job) error {
		if _, again := begun.LoadOrStore(j.ProjectID, true); !again && strings.HasPrefix(j.OrgID, "deaf") {
			left.Add(1)
			defer left.Done()
			<-stuck
			j.Data = map[string]string{"late": "yes"}
		}
		return nil
	}}
	for i := range 10 {
		r.put(fmt.Sprint("d", i), fmt.Sprint("deaf", i/5), "pause", nil, "work")
	}
	defer run(r.server("a", r.own(map[string]duework.Route{"pause": {Name: "pause", Steps: []duework.Step{work}}}), noWitness{}))()
	until(t, "a deaf one has begun", func() bool { return r.ask(`SELECT count(*) FROM due_work WHERE lease_owner IS NOT NULL`) != "0" })
	r.put("healthy", "well", "pause", nil, "work")
	r.gone("healthy")
	until(t, "the second try of the deaf ones", func() bool { return r.ask(`SELECT count(*) FROM due_work`) == "0" })
	close(stuck)
	left.Wait()
	r.looked()
	if n := r.ask(`SELECT count(*) FROM history WHERE row LIKE '%late%'`); n != "0" {
		t.Errorf("a step left behind changed %s rows", n)
	}
}

// Copies that may take long and do not move: a healthy job, and a closing, still find a place.
func TestLongCopiesLeaveRoom(t *testing.T) {
	r := newRig(t)
	away := newSilent()
	routes := map[string]duework.Route{"pause": {Name: "pause", Steps: []duework.Step{{Name: "dump", Limit: time.Hour, Do: away.hang}}},
		"resume": {Name: "resume", Steps: []duework.Step{{Name: "start"}}}, "delete": {Name: "delete", Steps: []duework.Step{{Name: storage.CloseStep}}}}
	for i := range 40 {
		r.put(fmt.Sprint("h", i), fmt.Sprint("o", i), "pause", nil, "dump")
	}
	defer run(r.server("s1", r.own(routes), noWitness{}))()
	defer close(away.letGo)
	until(t, "the copies have their places", func() bool { return away.begun.Load() >= 2 })
	for kind, step := range map[string]string{"resume": "start", "delete": storage.CloseStep} {
		for i := range 3 {
			if n := away.beside(r, fmt.Sprint(kind, "well", i), kind, step); n != 0 {
				t.Errorf("the %s waited until %d copies had ended", kind, n)
			}
		}
	}
	if n := away.begun.Load() - away.ended.Load(); n > 2 {
		t.Errorf("%d long copies at once", n)
	}
}

// A copy that says that it moves may go on for longer than a silent one.
func TestACopyThatMovesGoesOn(t *testing.T) {
	r := newRig(t)
	const still = 4 * time.Second
	var runs atomic.Int32
	dump := duework.Step{Name: "dump", Limit: time.Hour, Still: still, Do: func(ctx context.Context, _ *job) error {
		runs.Add(1)
		for end := time.Now().Add(2 * still); time.Now().Before(end); duework.Moving(ctx) {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(100 * time.Millisecond):
			}
		}
		return nil
	}}
	r.put("moves", "o", "pause", nil, "dump")
	defer run(r.server("s1", r.own(map[string]duework.Route{"pause": {Name: "pause", Steps: []duework.Step{dump}}}), noWitness{}))()
	r.gone("moves")
	if runs.Load() != 1 {
		t.Errorf("the copy ran %d times", runs.Load())
	}
}

// Customers with many big databases copy all the time on two servers (four places). Another customer has one small copy. One
// customer with many leaves it a place at once; two take all four, and it gets one long before they are through.
func TestManyLongCopiesLeaveAPlaceForAnotherCustomers(t *testing.T) {
	for _, bigs := range []int{1, 2} {
		t.Run(fmt.Sprintf("bigs=%d", bigs), func(t *testing.T) { smallCopyBesideBigOnes(t, bigs) })
	}
}

// copyCount counts the long copies that run, by server and organization.
type copyCount struct {
	mu            sync.Mutex
	running, most map[string]int
	done          int
}

func (c *copyCount) begins(key string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.running[key]++
	c.most[key] = max(c.most[key], c.running[key])
}

func (c *copyCount) ends(key string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.running[key]--
	c.done++
}

func (c *copyCount) now() (running, done int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, n := range c.running {
		running += n
	}
	return running, c.done
}

// step copies for three seconds, in pieces; the small customer's copy is done at once.
func (c *copyCount) step(server string) duework.Step {
	return duework.Step{Name: "copy", Limit: time.Hour, Do: func(ctx context.Context, j *job) error {
		if j.OrgID == "small" {
			return nil
		}
		c.begins(server + j.OrgID)
		defer c.ends(server + j.OrgID)
		for end := time.Now().Add(3 * time.Second); time.Now().Before(end); duework.Moving(ctx) {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(50 * time.Millisecond):
			}
		}
		return nil
	}}
}

func smallCopyBesideBigOnes(t *testing.T, bigs int) {
	t.Helper()
	r, copies := newRig(t), &copyCount{running: map[string]int{}, most: map[string]int{}}
	var ds []*duework.Dispatcher
	for _, name := range []string{"a", "b"} {
		ds = append(ds, r.server(name, r.own(map[string]duework.Route{"copy": {Name: "copy", Steps: []duework.Step{copies.step(name)}}}), noWitness{}))
	}
	const each = 20
	for b := range bigs {
		for i := range each {
			r.put(fmt.Sprint("big", b, "-", i), fmt.Sprint("big", b), "copy", nil, "copy")
		}
	}
	defer run(ds...)()
	until(t, "the big ones have every place they may have", func() bool { n, _ := copies.now(); return n == 2*bigs })
	r.put("s", "small", "copy", nil, "copy")
	r.gone("s")
	if _, n := copies.now(); n > bigs*each-bigs*4 {
		t.Errorf("%d of %d big copies were through before the small one", n, bigs*each)
	}
	copies.mu.Lock()
	defer copies.mu.Unlock()
	for key, n := range copies.most {
		if n > 1 {
			t.Errorf("%d copies of one organization at once on one server: %s", n, key)
		}
	}
}

// Jobs that servers died with take no place from the same customer's healthy jobs, one that has lived a while lets the
// next one run, and jobs that keep failing do not stand before new ones.
func TestWhoGoesFirst(t *testing.T) {
	r := newRig(t)
	claim := func(name string) (got []string) {
		jobs, err := r.store.ClaimRoutes(context.Background(), storage.RouteClaim{Owner: name, Lease: longLease, Limit: 8, PerOrg: 5,
			Known: r.runner(r.store).Known(), SecondDeath: 10 * time.Minute, ThirdDeath: 10 * time.Minute})
		if err != nil {
			t.Fatal(err)
		}
		for _, j := range jobs {
			got = append(got, j.ProjectID)
		}
		return got
	}
	for i := range 6 {
		r.mustClick("create", fmt.Sprint("s", i), "big")
	}
	r.mustClick("create", "well", "big")
	r.must(`UPDATE due_work SET due_at = due_at - interval '1 hour', attempts = 2, lease_owner = 'dead', lease_expires_at = clock_timestamp() - interval '1 hour' WHERE project_id LIKE 's%'`)
	if got := claim("n1"); len(got) != 2 {
		t.Errorf("handed out %v, want one of the six and the healthy one", got)
	}
	if got := claim("n2"); len(got) != 0 {
		t.Errorf("a second suspect beside the first: %v", got)
	}
	r.must(`UPDATE due_work SET updated_at = updated_at - interval '11 minutes' WHERE lease_owner = 'n1'`) // longer than what kills a server
	if got := claim("n3"); len(got) != 1 {
		t.Errorf("the first suspect runs long: handed out %v, want the next one", got)
	}
	r.must(`DELETE FROM due_work`)
	for i := range 30 {
		r.mustClick("create", fmt.Sprint("f", i), fmt.Sprint("o", i))
	}
	r.must(`UPDATE due_work SET failures = 3, due_at = due_at - interval '1 hour'`)
	r.mustClick("create", "new", "new")
	if got := claim("n4"); !strings.Contains(strings.Join(got, " "), "new") {
		t.Errorf("30 that fail stand before the new one: %v", got)
	}
}

// Two servers died with jobs of two customers. One of the two has all its places taken: the other still gets its turn.
func TestASuspectOfAFullCustomerHoldsNobodyUp(t *testing.T) {
	for _, route := range []string{"create", "pause"} {
		t.Run(route, func(t *testing.T) {
			r := newRig(t)
			for i := range 6 {
				r.mustClick(route, fmt.Sprint("big", i), "big")
			}
			r.mustClick(route, "small", "small")
			r.must(`UPDATE due_work SET lease_owner = 'x', attempts = 1, lease_expires_at = clock_timestamp() + interval '1 hour' WHERE project_id < 'big5'`)
			r.must(`UPDATE due_work SET lease_owner = 'dead', attempts = 2, lease_expires_at = clock_timestamp() - interval '2 hours' WHERE project_id = 'big5'`)
			r.must(`UPDATE due_work SET lease_owner = 'dead', attempts = 2, lease_expires_at = clock_timestamp() - interval '1 hour' WHERE project_id = 'small'`)
			jobs, err := r.store.ClaimRoutes(context.Background(), storage.RouteClaim{Owner: "n", Lease: longLease, Limit: 8, PerOrg: 5,
				Known: r.runner(r.store).Known(), SecondDeath: time.Second, ThirdDeath: time.Second})
			if err != nil || len(jobs) != 1 || jobs[0].ProjectID != "small" {
				t.Errorf("handed out %v, %v, want the other customer's job", jobs, err)
			}
		})
	}
}

// All five places of the customer are taken for long. A sixth pause is closed all the same, and then waits in its turn.
func TestTheClosingDoesNotWaitForAPlace(t *testing.T) {
	r := newRig(t)
	for i := range 6 {
		r.ready(fmt.Sprint("p", i))
		r.mustClick("pause", fmt.Sprint("p", i), "o")
	}
	r.must(`UPDATE due_work SET done = '{close}', lease_owner = 'dump', attempts = 1, lease_expires_at = clock_timestamp() + interval '1 hour' WHERE project_id <> 'p5'`)
	start(t, r.dsn, "a")
	until(t, "closed", func() bool { return strings.HasPrefix(r.row("p5"), "pause done=close ") })
	r.looked()
	if row := r.row("p5"); !strings.HasPrefix(row, "pause done=close ") || strings.Contains(r.things("p5"), "backup") || strings.Contains(r.things("p5"), "port") {
		t.Errorf("a sixth place was taken: %s, %s", row, r.things("p5"))
	}
}

// The alarm "nothing has moved for an hour": a job that fails again and again, one that waits for a machine and one that is
// always refused are seen; the seven days before a delete and a suspended account are not.
func TestOnlyWhatIsStuckIsOpenTooLong(t *testing.T) {
	r := newRig(t)
	routes := map[string]duework.Route{}
	var tried sync.Map
	answers := map[string]error{"fails": errors.New("no"), "machine": duework.Away(time.Second, "away"), "refused": storage.ErrOldNumber,
		"seven-days": duework.Sleep(7*24*time.Hour, "until its day"), "starting": duework.Later(time.Second, "starting")}
	for name, answer := range answers {
		routes[name] = duework.Route{Name: name, Steps: []duework.Step{{Name: "s", Do: func(context.Context, *job) error { tried.Store(name, true); return answer }}}}
		r.put(name, name, name, nil, "s")
	}
	routes["suspended"] = duework.Route{Name: "suspended", Opens: true, Steps: []duework.Step{{Name: "s"}}}
	r.must(`INSERT INTO stopped VALUES ('suspended')`)
	r.put("suspended", "suspended", "suspended", nil, "s")
	stop := run(r.server("a", r.own(routes), noWitness{}))
	until(t, "all were tried and have gone back", func() bool {
		return r.ask(`SELECT count(*) FROM due_work WHERE last_error <> '' AND lease_owner IS NULL`) == "6"
	})
	stop()
	// two hours later; the suspended account was looked at again in between
	r.must(`UPDATE due_work SET moved_at = moved_at - interval '2 hours' WHERE project_id <> 'suspended'`)
	got, err := r.store.OpenTooLong(context.Background(), time.Hour)
	slices.Sort(got)
	if want := []string{"fails", "machine", "refused", "starting"}; err != nil || !slices.Equal(got, want) {
		t.Errorf("open too long: %v, want %s (%v)", got, want, err)
	}
}
