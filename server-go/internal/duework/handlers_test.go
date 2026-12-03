package duework

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/scheduler"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

var handlerClock = time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)

type fakeSweeper struct {
	tasksNext    time.Time
	tasksWaiting bool
	present      bool
	cron         scheduler.CronSweep
	err          error
	swept        int
}

func (f *fakeSweeper) SweepTasks(context.Context, string) (time.Time, bool, bool, error) {
	f.swept++
	return f.tasksNext, f.tasksWaiting, f.present, f.err
}

func (f *fakeSweeper) SweepCron(context.Context, string) (scheduler.CronSweep, bool, error) {
	f.swept++
	return f.cron, f.present, f.err
}

type notified struct {
	kind, project string
	due           time.Time
}

func handlerFor(sw *fakeSweeper, state ProjectState, notes *[]notified) (Handler, Handler) {
	cfg := HandlerConfig{
		Sweeper: sw,
		State:   func(context.Context, string) (ProjectState, error) { return state, nil },
		Notify: func(_ context.Context, kind, project string, due time.Time) error {
			*notes = append(*notes, notified{kind, project, due})
			return nil
		},
		Safety: 5 * time.Minute, Idle: time.Hour,
		Now: func() time.Time { return handlerClock },
	}
	return NewTaskHandler(cfg), NewCronHandler(cfg)
}

func work(kind string) storage.DueWork {
	return storage.DueWork{Kind: kind, ProjectID: "proj"}
}

func TestATaskRowIsDueAgainWhenTheNextTaskIs(t *testing.T) {
	next := handlerClock.Add(90 * time.Second)
	sw := &fakeSweeper{present: true, tasksNext: next, tasksWaiting: true}
	var notes []notified
	tasks, _ := handlerFor(sw, ProjectServable, &notes)
	if out := tasks.Handle(context.Background(), work(storage.DueFunctionTasks)); out.Err != nil || !out.Next.Equal(next) {
		t.Fatalf("outcome %+v, want next %v", out, next)
	}
}

func TestATaskRowWithNothingWaitingFallsBackToTheSafetyInterval(t *testing.T) {
	sw := &fakeSweeper{present: true}
	var notes []notified
	tasks, _ := handlerFor(sw, ProjectServable, &notes)
	out := tasks.Handle(context.Background(), work(storage.DueFunctionTasks))
	if !out.Next.Equal(handlerClock.Add(5 * time.Minute)) {
		t.Fatalf("next %v, want the safety interval", out.Next)
	}
}

func TestAProjectThatIsGoneOrHasNoSchedulerDatabaseLosesItsRowWithoutTouchingTheTenant(t *testing.T) {
	for _, state := range []ProjectState{ProjectGone, ProjectNoScheduler} {
		sw := &fakeSweeper{present: true}
		var notes []notified
		tasks, cron := handlerFor(sw, state, &notes)
		for _, h := range []Handler{tasks, cron} {
			if out := h.Handle(context.Background(), work("x")); !out.Delete {
				t.Fatalf("state %v: outcome %+v, want the row deleted", state, out)
			}
		}
		if sw.swept != 0 {
			t.Fatalf("state %v: the tenant database was opened for a project that cannot be swept", state)
		}
	}
}

func TestAPausedProjectIsNotOpenedAndIsLookedAtAgainLater(t *testing.T) {
	sw := &fakeSweeper{present: true}
	var notes []notified
	tasks, _ := handlerFor(sw, ProjectPaused, &notes)
	out := tasks.Handle(context.Background(), work(storage.DueFunctionTasks))
	if sw.swept != 0 || out.Delete || !out.Next.Equal(handlerClock.Add(5*time.Minute)) {
		t.Fatalf("swept=%d outcome=%+v", sw.swept, out)
	}
}

func TestAProjectWithoutSchedulerTablesLosesItsRow(t *testing.T) {
	sw := &fakeSweeper{present: false}
	var notes []notified
	tasks, cron := handlerFor(sw, ProjectServable, &notes)
	if !tasks.Handle(context.Background(), work("x")).Delete || !cron.Handle(context.Background(), work("x")).Delete {
		t.Fatal("a database with no scheduler tables kept its rows")
	}
}

func TestASweepErrorIsAFailureNotACompletion(t *testing.T) {
	sw := &fakeSweeper{present: true, err: errors.New("tenant db down")}
	var notes []notified
	tasks, cron := handlerFor(sw, ProjectServable, &notes)
	for _, h := range []Handler{tasks, cron} {
		if out := h.Handle(context.Background(), work("x")); out.Err == nil {
			t.Fatalf("outcome %+v hid the error", out)
		}
	}
}

func TestCronEnqueuesWakeTheTaskRowAndTheCronRowFollowsTheNextJob(t *testing.T) {
	fire, next := handlerClock.Add(2*time.Minute), handlerClock.Add(3*time.Minute)
	sw := &fakeSweeper{present: true, cron: scheduler.CronSweep{Enqueued: fire, Next: next}}
	var notes []notified
	_, cron := handlerFor(sw, ProjectServable, &notes)
	out := cron.Handle(context.Background(), work(storage.DueFunctionCron))
	if !out.Next.Equal(next) {
		t.Fatalf("cron next %v, want %v", out.Next, next)
	}
	if len(notes) != 1 || notes[0].kind != storage.DueFunctionTasks || notes[0].project != "proj" || !notes[0].due.Equal(fire) {
		t.Fatalf("notified %+v, want the task row woken at %v", notes, fire)
	}
}

func TestACronRowWithNoJobsIdlesAtTheSlowInterval(t *testing.T) {
	sw := &fakeSweeper{present: true}
	var notes []notified
	_, cron := handlerFor(sw, ProjectServable, &notes)
	out := cron.Handle(context.Background(), work(storage.DueFunctionCron))
	if !out.Next.Equal(handlerClock.Add(time.Hour)) || len(notes) != 0 {
		t.Fatalf("outcome %+v notes %+v", out, notes)
	}
}

func TestAFailedWakeOfTheTaskRowFailsTheCronRunSoItIsNotLost(t *testing.T) {
	sw := &fakeSweeper{present: true, cron: scheduler.CronSweep{Enqueued: handlerClock, Next: handlerClock}}
	cfg := HandlerConfig{Sweeper: sw,
		State:  func(context.Context, string) (ProjectState, error) { return ProjectServable, nil },
		Notify: func(context.Context, string, string, time.Time) error { return errors.New("platform db down") },
		Safety: time.Minute, Idle: time.Hour, Now: func() time.Time { return handlerClock }}
	if out := NewCronHandler(cfg).Handle(context.Background(), work(storage.DueFunctionCron)); out.Err == nil {
		t.Fatalf("outcome %+v, want the wake failure surfaced", out)
	}
}

func TestAFarFutureTaskDoesNotParkTheRowBeyondTheSafetyInterval(t *testing.T) {
	sw := &fakeSweeper{present: true, tasksWaiting: true, tasksNext: handlerClock.Add(365 * 24 * time.Hour)}
	var notes []notified
	tasks, _ := handlerFor(sw, ProjectServable, &notes)
	if out := tasks.Handle(context.Background(), work(storage.DueFunctionTasks)); !out.Next.Equal(handlerClock.Add(5 * time.Minute)) {
		t.Fatalf("next %v, want the safety interval", out.Next)
	}
}

func TestACronJobThatCouldNotBeEnqueuedBacksTheRowOffInsteadOfIdlingForAnHour(t *testing.T) {
	sw := &fakeSweeper{present: true, cron: scheduler.CronSweep{Failures: 1}}
	var notes []notified
	_, cron := handlerFor(sw, ProjectServable, &notes)
	if out := cron.Handle(context.Background(), work(storage.DueFunctionCron)); out.Err == nil {
		t.Fatalf("outcome %+v, want a failure so the row retries", out)
	}
}
