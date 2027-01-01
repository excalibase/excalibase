package duework

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/lib/pq"

	"github.com/excalibase/provisioning-poc/internal/storage"
)

type (
	routeJob = storage.RouteJob
	doing    = func(context.Context, *routeJob) error
)

func says(err error) doing { return func(context.Context, *routeJob) error { return err } }

// oneRoute is a runner with one route and nobody who holds the project.
func oneRoute(f *fakeRoutes, route Route) *Runner {
	return &Runner{Store: f, Routes: map[string]Route{route.Name: route},
		Lock: func(context.Context, string) (func(), func(context.Context) bool, bool, error) {
			return func() {}, func(context.Context) bool { return true }, false, nil
		},
		Suspended: func(context.Context, string) (bool, error) { return false, nil }}
}

// goOn runs the job as it is saved, as the next claim would.
func goOn(t *testing.T, r *Runner, f *fakeRoutes) error {
	t.Helper()
	return r.Run(context.Background(), f.job)
}

func newJob(route Route) *fakeRoutes {
	return &fakeRoutes{job: routeJob{ProjectID: "p", OrgID: "o", Route: route.Name, Steps: route.Names()}}
}

func TestARouteRunsItsStepsInOrderAndEnds(t *testing.T) {
	var ran []string
	note := func(name string) Step {
		return Step{Name: name, Do: func(_ context.Context, j *routeJob) error {
			ran = append(ran, name)
			j.Data = map[string]string{"at": name}
			return nil
		}, Save: func(context.Context, *sql.Tx, *routeJob) error { ran = append(ran, "save "+name); return nil }}
	}
	var undone []bool
	route := Route{Name: "create", Steps: []Step{note("a"), {Name: "nothing"}, note("b")},
		Ended: func(_ context.Context, _ *sql.Tx, j *routeJob, u bool) error {
			undone = append(undone, u)
			ran = append(ran, "end at "+j.Data["at"])
			return nil
		}}
	f := newJob(route)
	if err := goOn(t, oneRoute(f, route), f); err != nil || !f.over {
		t.Fatalf("%v, over=%v", err, f.over)
	}
	if got := strings.Join(ran, ", "); got != "a, save a, b, save b, end at b" || !slices.Equal(undone, []bool{false}) {
		t.Errorf("ran %s, undone %v", got, undone)
	}
}

// Without its steps a route would look finished, and its row would be removed.
func TestARouteThisServerDoesNotKnowIsPutBack(t *testing.T) {
	f := newJob(Route{Name: "create", Steps: []Step{{Name: "a"}}})
	f.job.Route = "archive"
	if err := goOn(t, oneRoute(f, Route{Name: "create"}), f); err != nil || f.over || f.back != 1 {
		t.Errorf("%v, over=%v, put back %d times", err, f.over, f.back)
	}
}

func TestTheClosingStepGivesTheRowBack(t *testing.T) {
	route := Route{Name: "pause", Steps: []Step{{Name: storage.CloseStep}, {Name: "stop"}}}
	f := newJob(route)
	if err := goOn(t, oneRoute(f, route), f); err != nil || f.over || !slices.Equal(f.job.Done, []string{storage.CloseStep}) || f.rest != 0 {
		t.Errorf("%v, over=%v, done %v, rest %v", err, f.over, f.job.Done, f.rest)
	}
}

func TestABusyOrLostProjectIsPutBackWithoutAFailure(t *testing.T) {
	route := Route{Name: "pause", Steps: []Step{{Name: "a"}}}
	held := func(yes bool) func(context.Context) bool { return func(context.Context) bool { return yes } }
	for how, lock := range map[string]func(context.Context, string) (func(), func(context.Context) bool, bool, error){
		"busy": func(context.Context, string) (func(), func(context.Context) bool, bool, error) {
			return nil, nil, true, nil
		},
		"failed": func(context.Context, string) (func(), func(context.Context) bool, bool, error) {
			return nil, nil, false, errors.New("x")
		},
		"lost": func(context.Context, string) (func(), func(context.Context) bool, bool, error) {
			return func() {}, held(false), false, nil
		},
	} {
		f := newJob(route)
		r := oneRoute(f, route)
		r.Lock = lock
		if err := goOn(t, r, f); err != nil || f.back != 1 || f.job.Failures != 0 || len(f.job.Done) != 0 {
			t.Errorf("%s: %v, back %d, job %+v", how, err, f.back, f.job)
		}
	}
}

// Three failures turn a route round: the step that failed may have landed in part, so it is taken back too, last first.
func TestThreeFailuresTurnTheRouteRound(t *testing.T) {
	var undone []string
	undo := func(name string) doing {
		return func(context.Context, *routeJob) error { undone = append(undone, name); return nil }
	}
	ended := ""
	route := Route{Name: "create", Tries: 3, Steps: []Step{{Name: "a", Undo: undo("a")}, {Name: "b", Do: says(errors.New("no")), Undo: undo("b")}, {Name: "c", Undo: undo("c")}},
		Ended: func(_ context.Context, _ *sql.Tx, _ *routeJob, u bool) error {
			ended = fmt.Sprint("undone=", u)
			return nil
		}}
	f := newJob(route)
	r := oneRoute(f, route)
	var rests []time.Duration
	for range 3 {
		if err := goOn(t, r, f); err != nil {
			t.Fatal(err)
		}
		rests = append(rests, f.rest)
	}
	// An outage that nobody can ask about must fit between the tries.
	if !slices.Equal(rests, []time.Duration{30 * time.Second, 2 * time.Minute, 0}) {
		t.Errorf("rests %v", rests)
	}
	if !f.job.Undoing || f.job.Failures != 0 {
		t.Fatalf("not turned round: %+v", f.job)
	}
	if err := goOn(t, r, f); err != nil || ended != "undone=true" || strings.Join(undone, "") != "ba" {
		t.Errorf("%v, %s, taken back: %v", err, ended, undone)
	}
}

// Three steps that each fail once are three first failures, not three of one step.
func TestEachStepHasItsOwnTries(t *testing.T) {
	failed := map[string]bool{}
	var steps []Step
	for _, name := range []string{"a", "b", "c", "d"} {
		steps = append(steps, Step{Name: name, Do: func(context.Context, *routeJob) error {
			if name == "d" || failed[name] {
				return nil
			}
			failed[name] = true
			return errors.New("a short one")
		}})
	}
	route := Route{Name: "restore", Tries: 3, Steps: steps}
	f := newJob(route)
	r := oneRoute(f, route)
	for range 4 {
		if err := goOn(t, r, f); err != nil {
			t.Fatal(err)
		}
	}
	if !f.over || f.job.Undoing {
		t.Errorf("over=%v, job %+v", f.over, f.job)
	}
}

func TestARouteWithoutTriesOnlyGoesForward(t *testing.T) {
	route := Route{Name: "delete", Steps: []Step{{Name: "a", Do: says(ErrRefused)}}}
	f := newJob(route)
	r := oneRoute(f, route)
	for range 5 {
		if err := goOn(t, r, f); err != nil {
			t.Fatal(err)
		}
	}
	if f.job.Undoing || f.job.Failures != 5 || f.rest <= 0 {
		t.Errorf("job %+v, rest %v", f.job, f.rest)
	}
}

func TestHowAStepThatIsNotReadyIsPutBack(t *testing.T) {
	for name, c := range map[string]struct {
		answer error
		looks  int
		asleep bool
	}{
		"later": {Later(time.Minute, "starting"), 1, false},
		"away":  {Away(time.Minute, "the machine"), 0, false},
		"sleep": {Sleep(time.Minute, "its day"), 0, true},
	} {
		route := Route{Name: "create", Tries: 1, Steps: []Step{{Name: "a", Do: says(c.answer)}}}
		f := newJob(route)
		f.job.Hung = true
		if err := goOn(t, oneRoute(f, route), f); err != nil {
			t.Fatal(err)
		}
		if f.job.Looks != c.looks || f.job.Asleep != c.asleep || f.job.Hung || f.job.Failures != 0 || f.rest != time.Minute || f.note != c.answer.Error() {
			t.Errorf("%s: %+v, rest %v, note %q", name, f.job, f.rest, f.note)
		}
	}
}

func TestTooManyLooksTurnTheRouteRound(t *testing.T) {
	route := Route{Name: "create", Tries: 3, Steps: []Step{{Name: "a", Looks: 2, Do: says(Later(time.Second, "starting"))}}}
	f := newJob(route)
	r := oneRoute(f, route)
	for range 3 {
		if f.job.Undoing {
			t.Fatal("turned round too early")
		}
		if err := goOn(t, r, f); err != nil {
			t.Fatal(err)
		}
	}
	if !f.job.Undoing || f.job.Looks != 0 {
		t.Errorf("job %+v", f.job)
	}
}

func TestAFailureWhileAServiceOfOursIsAwayIsOurs(t *testing.T) {
	route := Route{Name: "create", Tries: 1, Steps: []Step{{Name: "a", Do: says(errors.New("no"))}}}
	f := newJob(route)
	r := oneRoute(f, route)
	r.Ours = []func(context.Context) error{func(context.Context) error { return nil }, func(context.Context) error { return errors.New("the vault is silent") }}
	if err := goOn(t, r, f); err == nil || f.job.Failures != 0 || f.job.Undoing || !f.job.Hung || !strings.Contains(f.note, "the vault is silent") {
		t.Errorf("%v, %+v, %q", err, f.job, f.note)
	}
}

func TestANewerNumberIsNoFailure(t *testing.T) {
	route := Route{Name: "create", Tries: 1, Steps: []Step{{Name: "a", Do: says(fmt.Errorf("the login: %w", storage.ErrOldNumber))}}}
	f := newJob(route)
	if err := goOn(t, oneRoute(f, route), f); !errors.Is(err, storage.ErrOldNumber) || f.job.Failures != 0 || f.job.Undoing || f.back != 1 {
		t.Errorf("%v, %+v", err, f.job)
	}
}

func TestALostRowIsLeftAlone(t *testing.T) {
	route := Route{Name: "create", Steps: []Step{{Name: "a"}, {Name: "b", Do: func(context.Context, *routeJob) error { panic("must not run") }}}}
	f := newJob(route)
	f.lost = true
	if err := goOn(t, oneRoute(f, route), f); !errors.Is(err, errLost) || f.back != 0 {
		t.Errorf("%v, put back %d times", err, f.back)
	}
}

// Every place where a kind's own code runs: an internal error there is a failure of that job, and the server lives on. Here it
// would end the test itself.
func TestAnInternalErrorInAKindsCodeIsAFailureOfItsJob(t *testing.T) {
	broken := func(context.Context, *sql.Tx, *routeJob) error { panic("broke") }
	does := func(context.Context, *routeJob) error { panic("broke") }
	for name, c := range map[string]struct {
		route  Route
		undo   bool
		change func(*Runner)
	}{
		"do":   {route: Route{Steps: []Step{{Name: "a", Do: does}}}},
		"undo": {route: Route{Steps: []Step{{Name: "a", Undo: does}}}, undo: true},
		"save": {route: Route{Steps: []Step{{Name: "a", Save: broken}}}},
		"end": {route: Route{Steps: []Step{{Name: "a"}}, Ended: func(ctx context.Context, tx *sql.Tx, j *routeJob, _ bool) error {
			return broken(ctx, tx, j)
		}}},
		"a question to a service": {route: Route{Steps: []Step{{Name: "a", Do: says(errors.New("no"))}}}, change: func(r *Runner) {
			r.Ours = []func(context.Context) error{func(context.Context) error { panic("broke") }}
		}},
		"the account": {route: Route{Opens: true, Steps: []Step{{Name: "a"}}}, change: func(r *Runner) {
			r.Suspended = func(context.Context, string) (bool, error) { panic("broke") }
		}},
		"the lease": {route: Route{Steps: []Step{{Name: "a"}}}, change: func(r *Runner) {
			r.Lock = func(context.Context, string) (func(), func(context.Context) bool, bool, error) { panic("broke") }
		}},
		"the error's own text": {route: Route{Steps: []Step{{Name: "a", Do: says((*brokenError)(nil))}}}},
	} {
		t.Run(name, func(t *testing.T) {
			c.route.Name = "delete"
			f := newJob(c.route)
			if c.undo {
				f.job.Undoing, f.job.Done = true, []string{"a"}
			}
			r := oneRoute(f, c.route)
			if c.change != nil {
				c.change(r)
			}
			if out := r.Handle(context.Background(), storage.DueWork{Job: &f.job}); !out.Settled || f.job.Failures != 1 || f.over || f.back != 1 {
				t.Errorf("%+v, over=%v, put back %d times with %q", f.job, f.over, f.back, f.note)
			}
		})
	}
}

type brokenError struct{ text string }

func (e *brokenError) Error() string { return e.text }

func TestWhyTheLeaseCouldNotBeTakenIsSaid(t *testing.T) {
	route := Route{Name: "delete", Steps: []Step{{Name: "a"}}}
	f := newJob(route)
	r := oneRoute(f, route)
	r.Lock = func(context.Context, string) (func(), func(context.Context) bool, bool, error) {
		return nil, nil, false, errors.New("too many connections")
	}
	if err := goOn(t, r, f); err != nil || f.job.Failures != 0 || !strings.Contains(f.note, "too many connections") {
		t.Errorf("%v, %+v, %q", err, f.job, f.note)
	}
}

// When even giving the row back breaks, its lease ends by itself and the server lives on.
func TestTheServerLivesOnWhenTheRowCannotBeGivenBack(t *testing.T) {
	route := Route{Name: "delete", Steps: []Step{{Name: "a"}}}
	f := newJob(route)
	r := oneRoute(f, route)
	r.Store = nil
	if out := r.Handle(context.Background(), storage.DueWork{Job: &f.job}); !out.Settled {
		t.Errorf("%+v", out)
	}
}

// The text of an error comes from anywhere: it must be one our database takes, or the row is never given back.
func TestTheNoteOfAFailureCanBeSaved(t *testing.T) {
	route := Route{Name: "delete", Steps: []Step{{Name: "a", Do: says(errors.New("caf\xc3 \x00 postgres://app:hidden@db/x " + strings.Repeat("long ", 9999)))}}}
	f := newJob(route)
	if err := goOn(t, oneRoute(f, route), f); err != nil || f.job.Failures != 1 {
		t.Errorf("%v, %+v", err, f.job)
	}
	if strings.ContainsAny(f.note, "\x00\xc3") || strings.Contains(f.note, "hidden") || len(f.note) > 600 {
		t.Errorf("the note is %q", f.note)
	}
}

func TestANameOurDatabaseDoesNotTakeIsRefused(t *testing.T) {
	for _, bad := range []string{"a\x00b", "caf\xc3"} {
		if err := checkData(map[string]string{"disk": bad}); !errors.Is(err, ErrRefused) {
			t.Errorf("%q: %v", bad, err)
		}
	}
}

// A step asked our own database while it was away: that is nobody's failure, and takes no good restore back.
func TestAStepThatFailsInAnOutageOfOurDatabaseIsNoFailure(t *testing.T) {
	for name, c := range map[string]struct {
		said error
		away error
	}{"it is still away": {errors.New("could not read the row"), driver.ErrBadConn}, "it was away for a moment": {ownDatabaseAway(fmt.Errorf("read the row: %w", &pq.Error{Code: "57P03"})), nil}} {
		route := Route{Name: "restore", Tries: 1, Steps: []Step{{Name: "a", Do: says(c.said)}}}
		f := newJob(route)
		f.askErr = c.away
		if _ = goOn(t, oneRoute(f, route), f); f.job.Failures != 0 || f.job.Undoing || f.job.Hung || f.back != 1 {
			t.Errorf("%s: %+v", name, f.job)
		}
	}
}

// A save that is too slow every time comes again, but not for ever: then the route turns round.
func TestASaveThatIsAlwaysTooSlowCountsAtSomePoint(t *testing.T) {
	late, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	slow := notSaved(late, context.DeadlineExceeded)
	if ended := notSaved(context.Background(), &pq.Error{Code: tookTooLong}); !ended.(later).counts {
		t.Error("a save our database ended for its length never counts")
	}
	route := Route{Name: "restore", Tries: 3, Steps: []Step{{Name: "a"}}}
	for name, atTheEnd := range map[string]bool{"a step": false, "the end": true} {
		f := newJob(route)
		f.saveErr, f.endErr = slow, slow
		if atTheEnd {
			f.saveErr, f.job.Done = nil, []string{"a"}
		}
		if err := goOn(t, oneRoute(f, route), f); err != nil || f.job.Looks != 1 || f.job.Failures != 0 {
			t.Errorf("%s, once: %v, %+v", name, err, f.job)
		}
		f.job.Looks, f.saveErr = maxLooks, nil
		if !atTheEnd {
			// the save of the step is slow, the one that turns round is not
			route := Route{Name: "restore", Tries: 3, Steps: []Step{{Name: "a", Do: says(slow)}}}
			_ = goOn(t, oneRoute(f, route), f)
		} else {
			_ = goOn(t, oneRoute(f, route), f)
		}
		if !f.job.Undoing {
			t.Errorf("%s, for the last time: %+v", name, f.job)
		}
	}
}

func TestASuspendedAccountSleepsAndItsUndoGoesOn(t *testing.T) {
	ran := false
	route := Route{Name: "create", Opens: true, Steps: []Step{{Name: "a", Do: func(context.Context, *routeJob) error { ran = true; return nil }}}}
	f := newJob(route)
	r := oneRoute(f, route)
	r.Suspended = func(context.Context, string) (bool, error) { return true, nil }
	if err := goOn(t, r, f); err != nil || ran || !f.job.Asleep {
		t.Errorf("%v, ran=%v, %+v", err, ran, f.job)
	}
	r.Suspended = func(context.Context, string) (bool, error) { return false, errors.New("x") }
	if err := goOn(t, r, f); err != nil || ran || f.job.Asleep || f.job.Failures != 0 {
		t.Errorf("unreadable: %v, ran=%v, %+v", err, ran, f.job)
	}
	f.job.Undoing, f.job.Done = true, []string{"a"}
	if err := goOn(t, r, f); err != nil || !f.over {
		t.Errorf("the undo waits for a suspended account: %v, %+v", err, f.job)
	}
}

// A password never reaches the row, and the undo still knows what the steps before have made.
func TestWhatMayNotBeSavedIsLeftOutAndTheRestStays(t *testing.T) {
	for name, bad := range map[string]map[string]string{"secret": {"ownerPassword": "hunter2"}, "big": {"note": strings.Repeat("x", 201)}} {
		var undoSaw map[string]string
		leaky := func(_ context.Context, j *routeJob) error {
			for k, v := range bad {
				j.Data[k] = v
			}
			return nil
		}
		route := Route{Name: "create", Tries: 3, Steps: []Step{
			{Name: "names", Do: func(_ context.Context, j *routeJob) error { j.Data = map[string]string{"disk": "disk-1"}; return nil },
				Undo: func(_ context.Context, j *routeJob) error { undoSaw = j.Data; return nil }},
			{Name: "leak", Do: leaky}}}
		f := newJob(route)
		r := oneRoute(f, route)
		if err := goOn(t, r, f); err != nil || !f.job.Undoing || len(f.job.Data) != 1 {
			t.Errorf("%s: %v, %+v", name, err, f.job)
		}
		if err := goOn(t, r, f); err != nil || undoSaw["disk"] != "disk-1" {
			t.Errorf("%s: %v, the undo saw %v", name, err, undoSaw)
		}
	}
}

func TestAStepThatHangsIsEndedAndLeftBehind(t *testing.T) {
	late := make(chan struct{})
	defer close(late)
	for name, step := range map[string]Step{
		"listens":  {Name: "a", Limit: time.Millisecond, Do: func(ctx context.Context, _ *routeJob) error { <-ctx.Done(); return ctx.Err() }},
		"is deaf":  {Name: "a", Limit: time.Millisecond, Do: func(_ context.Context, j *routeJob) error { <-late; j.Data["late"] = "yes"; return nil }},
		"is still": {Name: "a", Limit: time.Hour, Still: time.Millisecond, Do: func(ctx context.Context, _ *routeJob) error { <-ctx.Done(); return ctx.Err() }},
	} {
		route := Route{Name: "delete", Steps: []Step{step}}
		f := newJob(route)
		f.job.Data = map[string]string{"disk": "d"}
		if err := goOn(t, oneRoute(f, route), f); err != nil || !f.job.Hung || f.job.Failures != 1 || len(f.job.Data) != 1 {
			t.Errorf("%s: %v, %+v", name, err, f.job)
		}
	}
}

func TestALongCopyWaitsForAPlace(t *testing.T) {
	route := Route{Name: "pause", Steps: []Step{{Name: "dump", Limit: time.Hour, Do: says(nil)}}}
	f := newJob(route)
	r := oneRoute(f, route)
	leave, _ := r.long.enter("o", time.Now())
	if err := goOn(t, r, f); err != nil || f.over || f.job.Failures != 0 || f.note == "" {
		t.Errorf("%v, over=%v, %+v", err, f.over, f.job)
	}
	leave()
	if err := goOn(t, r, f); err != nil || !f.over {
		t.Errorf("%v, over=%v, %q", err, f.over, f.note)
	}
}

func TestAnOutageOfOurDatabaseDuringASaveIsNoFailure(t *testing.T) {
	away := []error{driver.ErrBadConn, sql.ErrConnDone, &pq.Error{Code: "53100"}, &pq.Error{Code: "57P01"}, fmt.Errorf("save: %w", context.DeadlineExceeded)}
	route := Route{Name: "create", Tries: 1, Steps: []Step{{Name: "a"}}}
	for _, err := range away {
		f := newJob(route)
		f.saveErr = err
		if runErr := goOn(t, oneRoute(f, route), f); runErr != nil || f.job.Failures != 0 || f.job.Undoing || f.rest != 5*time.Second {
			t.Errorf("%v: %v, %+v, rest %v", err, runErr, f.job, f.rest)
		}
	}
	f := newJob(Route{Name: "delete", Steps: []Step{{Name: "a"}}})
	f.endErr = &pq.Error{Code: "23505"}
	if err := goOn(t, oneRoute(f, Route{Name: "delete", Steps: []Step{{Name: "a"}}}), f); err != nil || f.job.Failures != 1 {
		t.Errorf("a refused end: %v, %+v", err, f.job)
	}
}

// The turn cannot be saved: the job goes back as it was, and its step is tried once more before it turns round.
func TestATurnThatCannotBeSavedIsTriedAgain(t *testing.T) {
	no := errors.New("no")
	route := Route{Name: "create", Tries: 1, Steps: []Step{{Name: "a", Do: says(no)}}}
	f := newJob(route)
	r := oneRoute(f, route)
	f.saveErr = driver.ErrBadConn
	if err := goOn(t, r, f); !errors.Is(err, no) || f.job.Undoing || f.job.Failures != 0 || len(f.job.Done) != 0 {
		t.Errorf("%v, %+v", err, f.job)
	}
	f.saveErr, f.lost = nil, true
	if err := goOn(t, r, f); !errors.Is(err, no) || f.job.Undoing {
		t.Errorf("lost: %v, %+v", err, f.job)
	}
	f.lost = false
	if err := goOn(t, r, f); err != nil || !f.job.Undoing {
		t.Errorf("%v, %+v", err, f.job)
	}
}

func TestAServerThatStopsGivesItsRowBackOnce(t *testing.T) {
	ctx, stop := context.WithCancel(context.Background())
	route := Route{Name: "create", Tries: 1, Steps: []Step{{Name: "a", Do: func(ctx context.Context, _ *routeJob) error { stop(); <-ctx.Done(); return ctx.Err() }}}}
	f := newJob(route)
	f.backErr = errors.New("away")
	if err := oneRoute(f, route).Run(ctx, f.job); err == nil || f.back != 1 || f.tried.Failures != 0 || f.tried.Undoing {
		t.Errorf("%v, put back %d times", err, f.back)
	}
	if err := oneRoute(f, route).Run(ctx, f.job); err == nil || f.back != 2 || f.tried.Failures != 0 || f.tried.Undoing {
		t.Errorf("stopped before it began: %v, %d", err, f.back)
	}
}

func TestPuttingBackIsTriedAgainWhileTheDatabaseIsAway(t *testing.T) {
	route := Route{Name: "create", Steps: []Step{{Name: "a", Do: says(Away(time.Second, "x"))}}}
	f := newJob(route)
	f.backFails = 2
	if err := goOn(t, oneRoute(f, route), f); err != nil || f.back != 3 {
		t.Errorf("%v after %d tries", err, f.back)
	}
}

func TestWhatAServerKnows(t *testing.T) {
	r := &Runner{Routes: map[string]Route{"create": {Name: "create", GoesOn: true, Steps: []Step{{Name: "a"}, {Name: "b"}}, Retired: []string{"old"}}, "delete": {Name: "delete"}}}
	if known := r.Known(); len(known) != 2 || strings.Join(known["create"], " ") != "a b old" || len(known["delete"]) != 0 {
		t.Errorf("known %v", known)
	}
	if on := r.goOn(); !slices.Equal(on, []string{"create"}) {
		t.Errorf("goes on %v", on)
	}
}

func TestMovingOutsideAStepDoesNothing(t *testing.T) { Moving(context.Background()) }
