package importrun

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/tableimport"
)

const project = "proj_a"

var errRefused = errors.New("row 3 is not a number")

func describe(err error) Failure {
	if errors.Is(err, errRefused) {
		return Failure{Status: 422, Message: err.Error(), Known: true,
			RowErrors: []tableimport.RowError{{Line: 3, Value: "secret", Message: "not a number"}}}
	}
	return Failure{Status: 500, Message: "the import failed"}
}

type fakeProbe struct {
	gone   bool
	status string
	err    error
	ended  []string
}

func (p *fakeProbe) Exists(string) (bool, error) { return !p.gone, nil }
func (p *fakeProbe) TxStatus(context.Context, string, string) (string, error) {
	return p.status, p.err
}
func (p *fakeProbe) EndSessions(_ context.Context, _, tag string) error {
	p.ended = append(p.ended, tag)
	return nil
}

func newRunner(store Store, probe Probe) *Runner {
	r := NewRunner(store, probe, describe)
	r.syncWait = 20 * time.Millisecond
	return r
}

func start(t *testing.T, r *Runner, work Work) *Handle {
	t.Helper()
	h, err := r.Start(context.Background(), Run{ProjectID: project, Schema: "public", Table: "t", Mode: "create"}, work, func() {})
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	return h
}

func stored(t *testing.T, s Store, id string) Run {
	t.Helper()
	run, err := s.Get(context.Background(), project, id)
	if err != nil || run == nil {
		t.Fatalf("get %s: %v %v", id, run, err)
	}
	return *run
}

func TestAQuickRunAnswersWithItsResult(t *testing.T) {
	store := NewMemoryStore()
	r := newRunner(store, &fakeProbe{})
	h := start(t, r, func(ctx context.Context, h tableimport.Hooks) (tableimport.Result, error) {
		return tableimport.Result{Rows: 7}, nil
	})
	run, err, done := h.Await(context.Background(), false)
	if !done || err != nil || run.Status != Completed || run.Rows != 7 {
		t.Fatalf("got %+v %v %v", run, err, done)
	}
	if got := stored(t, store, run.ID); got.Status != Completed || got.FinishedAt == nil {
		t.Fatalf("stored %+v", got)
	}
}

func TestAQuickRefusalKeepsItsError(t *testing.T) {
	store := NewMemoryStore()
	h := start(t, newRunner(store, &fakeProbe{}), func(context.Context, tableimport.Hooks) (tableimport.Result, error) {
		return tableimport.Result{}, errRefused
	})
	run, err, done := h.Await(context.Background(), false)
	if !done || !errors.Is(err, errRefused) || run.Status != Failed {
		t.Fatalf("got %+v %v %v", run, err, done)
	}
	got := stored(t, store, run.ID)
	if got.ErrorStatus != 422 || got.Error != errRefused.Error() || got.Public().RowErrors[0].Value != "" {
		t.Fatalf("stored %+v", got)
	}
}

func TestALongRunAnswersRunningAndOutlivesTheRequest(t *testing.T) {
	store := NewMemoryStore()
	r := newRunner(store, &fakeProbe{})
	gate := make(chan struct{})
	ctx, cancel := context.WithCancel(context.Background())
	released := false
	h, err := r.Start(ctx, Run{ProjectID: project}, func(runCtx context.Context, _ tableimport.Hooks) (tableimport.Result, error) {
		<-gate
		return tableimport.Result{Rows: 1}, runCtx.Err()
	}, func() { released = true })
	if err != nil {
		t.Fatal(err)
	}
	run, _, done := h.Await(context.Background(), false)
	if done || run.Status != Running || run.ID == "" {
		t.Fatalf("got %+v %v", run, done)
	}
	cancel()
	if released {
		t.Fatal("released before the run ended")
	}
	close(gate)
	if !r.Wait(context.Background()) || !released || stored(t, store, run.ID).Status != Completed {
		t.Fatalf("run did not complete: %+v released=%v", stored(t, store, run.ID), released)
	}
}

func TestAsyncAnswersAtOnce(t *testing.T) {
	r := newRunner(NewMemoryStore(), &fakeProbe{})
	r.syncWait = time.Hour
	gate := make(chan struct{})
	defer close(gate)
	h := start(t, r, func(context.Context, tableimport.Hooks) (tableimport.Result, error) {
		<-gate
		return tableimport.Result{}, nil
	})
	if _, _, done := h.Await(context.Background(), true); done {
		t.Fatal("async waited")
	}
}

func TestALostCommitAnswerIsReadFromTheDatabase(t *testing.T) {
	for status, want := range map[string]Status{txCommitted: Completed, txAborted: Failed, "": Running} {
		store := NewMemoryStore()
		h := start(t, newRunner(store, &fakeProbe{status: status}), func(ctx context.Context, hooks tableimport.Hooks) (tableimport.Result, error) {
			if err := hooks.Begun(ctx, "42"); err != nil {
				return tableimport.Result{}, err
			}
			return tableimport.Result{}, errors.New("connection reset")
		})
		run, err, _ := h.Await(context.Background(), false)
		if run.Status != want || (want == Failed) != (err != nil) {
			t.Errorf("tx %q: got %s %v, want %s", status, run.Status, err, want)
		}
	}
}

func TestARunSettledByTheReaperMayNotStartWriting(t *testing.T) {
	store := NewMemoryStore()
	var begunErr error
	h := start(t, newRunner(store, &fakeProbe{}), func(ctx context.Context, hooks tableimport.Hooks) (tableimport.Result, error) {
		run := store.all()[0]
		run.Status = Failed
		if ok, _ := store.Settle(ctx, run); !ok {
			t.Error("reaper could not settle")
		}
		begunErr = hooks.Begun(ctx, "42")
		return tableimport.Result{}, begunErr
	})
	h.Await(context.Background(), false)
	if !h.r.Wait(context.Background()) || begunErr == nil {
		t.Fatal("a settled run was allowed to write")
	}
}

func orphan(t *testing.T, store Store, age time.Duration, txID string) string {
	t.Helper()
	at := stamp(time.Now().Add(-age))
	run := Run{ID: "imp-1", ProjectID: project, Status: Running, StartedAt: at, HeartbeatAt: at, TxID: txID}
	if err := store.Insert(context.Background(), run); err != nil {
		t.Fatal(err)
	}
	return run.ID
}

func TestReapSettlesARunAStoppedServerLeft(t *testing.T) {
	cases := []struct {
		name  string
		age   time.Duration
		txID  string
		probe fakeProbe
		want  Status
		ends  int
	}{
		{"still beating", time.Second, "42", fakeProbe{status: txAborted}, Running, 0},
		{"never wrote", time.Hour, "", fakeProbe{err: errors.New("down")}, Failed, 0},
		{"committed", time.Hour, "42", fakeProbe{status: txCommitted}, Completed, 0},
		{"rolled back", time.Hour, "42", fakeProbe{status: txAborted}, Failed, 0},
		{"session left open", 2 * time.Minute, "42", fakeProbe{status: txInProgress}, Running, 1},
		{"database away", 2 * time.Minute, "42", fakeProbe{err: errors.New("down")}, Running, 0},
		{"database away too long", 2 * time.Hour, "42", fakeProbe{err: errors.New("down")}, Unknown, 0},
		{"transaction forgotten", 2 * time.Hour, "42", fakeProbe{}, Unknown, 0},
		{"project deleted", time.Hour, "42", fakeProbe{gone: true}, Failed, 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			store, probe := NewMemoryStore(), c.probe
			id := orphan(t, store, c.age, c.txID)
			if _, err := newRunner(store, &probe).ReapOnce(context.Background()); err != nil {
				t.Fatal(err)
			}
			if got := stored(t, store, id); got.Status != c.want || len(probe.ended) != c.ends {
				t.Fatalf("got %s ended=%v, want %s", got.Status, probe.ended, c.want)
			}
		})
	}
}

type leader bool

func (l leader) IsLeader(context.Context) (bool, error) { return bool(l), nil }

func TestOnlyTheLeaderReaps(t *testing.T) {
	for _, leads := range []bool{false, true} {
		store := NewMemoryStore()
		id := orphan(t, store, time.Hour, "")
		stop := newRunner(store, &fakeProbe{}).StartReaper(context.Background(), leader(leads), time.Hour)
		time.Sleep(50 * time.Millisecond)
		stop()
		if got := stored(t, store, id).Status; (got == Failed) != leads {
			t.Fatalf("leader=%v left %s", leads, got)
		}
	}
}

func TestAHeartbeatThatCannotBeWrittenStopsTheRun(t *testing.T) {
	store := &deafStore{MemoryStore: NewMemoryStore()}
	r := newRunner(store, &fakeProbe{})
	r.heartbeatEvery = time.Millisecond
	h := start(t, r, func(ctx context.Context, _ tableimport.Hooks) (tableimport.Result, error) {
		<-ctx.Done()
		return tableimport.Result{}, ctx.Err()
	})
	if !r.Wait(context.Background()) {
		t.Fatal("still running")
	}
	if run, _, _ := h.Await(context.Background(), false); run.Status != Failed {
		t.Fatalf("got %+v", run)
	}
}

type deafStore struct{ *MemoryStore }

func (deafStore) Heartbeat(context.Context, string, string, time.Time) (bool, error) {
	return false, errors.New("cut off")
}

func TestAPanicInTheWorkIsRecorded(t *testing.T) {
	store := NewMemoryStore()
	h := start(t, newRunner(store, &fakeProbe{}), func(context.Context, tableimport.Hooks) (tableimport.Result, error) {
		panic("boom")
	})
	run, err, done := h.Await(context.Background(), false)
	if !done || err == nil || run.Status != Failed {
		t.Fatalf("got %+v %v %v", run, err, done)
	}
}

// A database that is restarting or paused answers later: a live server leaves the run to the reaper's retries, as for
// a stopped server's run.
func TestAnOutcomeThatCannotBeReadYetIsNotCalledUnknownAtOnce(t *testing.T) {
	for name, probe := range map[string]*fakeProbe{"database away": {err: errors.New("starting up")}, "still committing": {status: txInProgress}} {
		t.Run(name, func(t *testing.T) { assertLeftToTheReaper(t, probe) })
	}
}

// assertLeftToTheReaper loses a commit's answer while probe cannot say, then lets the database answer.
func assertLeftToTheReaper(t *testing.T, probe *fakeProbe) {
	t.Helper()
	store := NewMemoryStore()
	r := newRunner(store, probe)
	beat := time.Now().Add(time.Minute).UTC()
	h := start(t, r, func(ctx context.Context, hooks tableimport.Hooks) (tableimport.Result, error) {
		if err := hooks.Begun(ctx, "42"); err != nil {
			return tableimport.Result{}, err
		}
		// The last beat is what the hour of retries counts from: it must not be written over.
		if _, err := store.Heartbeat(ctx, project, store.all()[0].ID, beat); err != nil {
			return tableimport.Result{}, err
		}
		return tableimport.Result{}, errors.New("connection reset")
	})
	run, err, ended := h.Await(context.Background(), false)
	r.Wait(context.Background())
	if ended {
		t.Fatal("answered as ended")
	}
	if got := stored(t, store, run.ID); err != nil || run.Status != Running || !got.Accepted || !got.Checking || got.Status != Running || !got.HeartbeatAt.Time.Equal(beat) {
		t.Fatalf("got %+v %v, stored %+v", run, err, got)
	}
	if _, err := store.Heartbeat(context.Background(), project, run.ID, time.Now().Add(-2*time.Minute)); err != nil {
		t.Fatal(err)
	}
	probe.err, probe.status = nil, txCommitted
	if _, err := r.ReapOnce(context.Background()); err != nil || stored(t, store, run.ID).Status != Completed {
		t.Fatalf("after the database answered: %+v %v", stored(t, store, run.ID), err)
	}
}
