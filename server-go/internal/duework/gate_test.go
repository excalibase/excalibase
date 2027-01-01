package duework

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/storage"
)

var errNo = errors.New("no")

func TestTheGateComparesBeforeAnythingRuns(t *testing.T) {
	for name, c := range map[string]struct {
		last, noted, seen int64
		askErr, noteErr   error
		note              fakeNote
		older, fails      bool
		wantNote          int64
	}{
		"nothing new":                  {last: 7, noted: 7, seen: 7, wantNote: 7},
		"new work is noted":            {last: 9, noted: 7, seen: 7, wantNote: 9},
		"the first start ever":         {last: 0, noted: 0, seen: WitnessMissing, wantNote: 0},
		"the database is older":        {last: 9, noted: 6, seen: 7, older: true, wantNote: 7},
		"the note is lost":             {last: 9, noted: 6, seen: WitnessMissing, older: true, wantNote: WitnessMissing},
		"the database does not answer": {noted: 7, seen: 7, askErr: errNo, fails: true, wantNote: 7},
		"no note of our own":           {last: 9, noted: 7, seen: 7, noteErr: errNo, fails: true, wantNote: 7},
		"the note cannot be read":      {last: 9, noted: 7, seen: 7, note: fakeNote{seenErr: errNo}, fails: true, wantNote: 7},
		"the first note is forbidden":  {seen: WitnessMissing, note: fakeNote{raiseErr: errNo}, fails: true, wantNote: WitnessMissing},
	} {
		store, note := &fakeRoutes{last: c.last, noted: c.noted, askErr: c.askErr, noteErr: c.noteErr}, &fakeNote{seen: c.seen, seenErr: c.note.seenErr, raiseErr: c.note.raiseErr}
		older, err := (&Gate{Store: store, Witness: note}).Older(context.Background())
		if older != c.older || (err != nil) != c.fails || note.seen != c.wantNote {
			t.Errorf("%s: older=%v, %v, note %d, want %d", name, older, err, note.seen, c.wantNote)
		}
	}
}

func TestStaffLetTheQueueGoOn(t *testing.T) {
	store, note := &fakeRoutes{last: 3, noted: 3}, &fakeNote{seen: 900}
	gate := &Gate{Store: store, Witness: note}
	if err := gate.Accept(context.Background()); err != nil || store.accepted != 1 || note.seen != store.noted {
		t.Fatalf("%v, note %d, ours %d", err, note.seen, store.noted)
	}
	if older, err := gate.Older(context.Background()); older || err != nil {
		t.Errorf("still stopped: %v, %v", older, err)
	}
	store.askErr = errNo
	if err := gate.Accept(context.Background()); !errors.Is(err, errNo) {
		t.Error(err)
	}
	store.noteErr = errNo
	if err := gate.Accept(context.Background()); !errors.Is(err, errNo) {
		t.Error(err)
	}
}

func lane(store *fakeRoutes, note *fakeNote) routeRows {
	route := Route{Name: "create", GoesOn: true, Steps: []Step{{Name: "a"}}}
	d := NewRouteDispatcher(Config{Owner: "s", Lease: time.Minute, Concurrency: 8, Limit: 8}, oneRoute(store, route), storage.RouteClaim{PerOrg: 5}, note)
	return d.cfg.Store.(routeRows)
}

func claimRows(rows routeRows) ([]storage.DueWork, error) {
	return rows.ClaimDueWork(context.Background(), "s#1", time.Now(), time.Minute, 3, nil)
}

func TestAClaimAsksForWhatThisServerCanDo(t *testing.T) {
	store := &fakeRoutes{hand: []storage.RouteJob{{ProjectID: "p", Owner: "s#1", Attempts: 2, Route: "create"}}}
	rows, err := claimRows(lane(store, &fakeNote{}))
	if err != nil || len(rows) != 1 || rows[0].Kind != storage.DueProject || rows[0].ProjectID != "p" || rows[0].Owner != "s#1" || rows[0].Job == nil || rows[0].Job.Route != "create" {
		t.Fatalf("%+v, %v", rows, err)
	}
	claim := store.claims[0]
	if claim.Owner != "s#1" || claim.Limit != 3 || claim.PerOrg != 5 || claim.Closings != 2 || claim.Spare != 4 || claim.Stopped || len(claim.Known) != 1 || len(claim.GoOn) != 1 {
		t.Errorf("asked for %+v", claim)
	}
	if ok, err := lane(store, &fakeNote{}).ExtendDueWork(context.Background(), storage.DueProject, "p", "s#1", time.Now(), time.Minute); !ok || err != nil || store.extendedRows != 1 {
		t.Errorf("extended %v, %v", ok, err)
	}
}

func TestAnOlderDatabaseAsksOnlyForNewClicks(t *testing.T) {
	store := &fakeRoutes{last: 9, noted: 6, hand: []storage.RouteJob{{ProjectID: "p"}}}
	if rows, err := claimRows(lane(store, &fakeNote{seen: 7})); err != nil || len(rows) != 1 || !store.claims[0].Stopped {
		t.Errorf("%v, %v, %+v", rows, err, store.claims)
	}
}

func TestAClaimThatFailedIsGivenBack(t *testing.T) {
	store := &fakeRoutes{claimErr: errNo}
	rows := lane(store, &fakeNote{})
	if _, err := claimRows(rows); !errors.Is(err, errNo) || len(store.freed) != 1 || store.freed[0] != "s#1" {
		t.Errorf("%v, freed %v", err, store.freed)
	}
	// After an outage the servers that still live give their rows back first.
	store.claimErr = nil
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := rows.ClaimDueWork(ctx, "s#2", time.Now(), time.Minute, 3, nil); !errors.Is(err, context.Canceled) || len(store.claims) != 1 {
		t.Errorf("%v, %d claims", err, len(store.claims))
	}
}

func TestNothingIsClaimedWhenTheNoteCannotBeRead(t *testing.T) {
	store := &fakeRoutes{}
	if _, err := claimRows(lane(store, &fakeNote{seenErr: errNo})); !errors.Is(err, errNo) || len(store.claims) != 0 {
		t.Errorf("%v, %d claims", err, len(store.claims))
	}
}

// numbering hands out a job, and with it a number that is not noted yet.
type numbering struct{ *fakeRoutes }

func (n numbering) ClaimRoutes(ctx context.Context, claim storage.RouteClaim) ([]storage.RouteJob, error) {
	n.last++
	return n.fakeRoutes.ClaimRoutes(ctx, claim)
}

func TestAClaimedJobWaitsWhenItsNumberCannotBeNoted(t *testing.T) {
	store := &fakeRoutes{hand: []storage.RouteJob{{ProjectID: "p"}}}
	rows := lane(store, &fakeNote{raiseErr: errNo})
	rows.runner.Store = numbering{store}
	rows.gate.Store = rows.runner.Store
	if got, err := claimRows(rows); !errors.Is(err, errNo) || len(got) != 0 || store.back != 1 {
		t.Errorf("%v, %v, put back %d times", got, err, store.back)
	}
}

func TestTheRunnerSettlesItsOwnRow(t *testing.T) {
	route := Route{Name: "create", Steps: []Step{{Name: "a", Do: says(storage.ErrOldNumber)}}}
	f := newJob(route)
	if out := oneRoute(f, route).Handle(context.Background(), storage.DueWork{ProjectID: "p", Job: &f.job}); !out.Settled {
		t.Errorf("outcome %+v", out)
	}
}

// A message for a row that runs here makes the server look whether it is still its own; any other message does no harm.
func TestAWokenHolderStopsWhenItsRowIsGone(t *testing.T) {
	store := newFakeStore(row("k", "p", 1))
	store.extendOK = false
	began, stopped := make(chan struct{}), make(chan struct{})
	d := New(Config{Store: store, Owner: "a", Lease: time.Hour, Heartbeat: time.Hour, AtOnce: true, Handlers: map[string]Handler{"k": handlerFunc(func(ctx context.Context, _ storage.DueWork) Outcome {
		close(began)
		<-ctx.Done()
		if !errors.Is(context.Cause(ctx), errLeaseLost) {
			t.Errorf("stopped by %v", context.Cause(ctx))
		}
		close(stopped)
		return Outcome{}
	})}})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { d.Run(ctx, time.Hour); close(done) }()
	d.Wake("nobody knows it")
	<-began
	d.Wake("p")
	<-stopped
	cancel()
	<-done
}

// A server with one place takes the next row as soon as the place is free, not only when it looks again by itself.
func TestTheNextRowIsTakenAsSoonAsAPlaceIsFree(t *testing.T) {
	store := newFakeStore(row("k", "a", 1), row("k", "b", 1), row("k", "c", 1))
	ran := make(chan string, 3)
	d := New(Config{Store: store, Owner: "s", Lease: time.Hour, Concurrency: 1, Limit: 1, AtOnce: true, Handlers: map[string]Handler{"k": handlerFunc(func(_ context.Context, work storage.DueWork) Outcome {
		ran <- work.ProjectID
		return Outcome{Settled: true}
	})}})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { d.Run(ctx, time.Hour); close(done) }()
	d.Wake("")
	for range 3 {
		select {
		case <-ran:
		case <-time.After(time.Minute):
			t.Fatal("a row waits although the place is free")
		}
	}
	cancel()
	<-done
}

// besideNote lets another server do its whole first start, and a click, just before our n-th word with the note.
type besideNote struct {
	*fakeNote
	before int
	other  func()
}

func (n *besideNote) word() {
	if n.before--; n.before == 0 {
		n.other()
	}
}

func (n *besideNote) Seen(ctx context.Context) (int64, error) { n.word(); return n.fakeNote.Seen(ctx) }

func (n *besideNote) Raise(ctx context.Context, number int64) error {
	n.word()
	return n.fakeNote.Raise(ctx, number)
}

// Two first servers at once: whichever makes the note, neither takes our new database for an older one, also when the other has
// given out a number in between, and the note keeps that number.
func TestTwoFirstServersAgreeOnOneNote(t *testing.T) {
	for at := 1; at <= 4; at++ {
		firstBesideAnother(t, at)
	}
}

// firstBesideAnother starts our first server while another one comes before our word number at with the note.
func firstBesideAnother(t *testing.T, at int) {
	t.Helper()
	store, note := &fakeRoutes{}, &fakeNote{seen: WitnessMissing}
	other, began := &Gate{Store: store, Witness: note}, false
	ours := &Gate{Store: store, Witness: &besideNote{fakeNote: note, before: at, other: func() {
		began = true
		for range 2 { // its start, then the look after its first click
			if err := other.Open(context.Background()); err != nil {
				t.Errorf("before our word %d: the other server: %v", at, err)
			}
			store.last = 5
		}
	}}}
	if older, err := ours.Older(context.Background()); older || err != nil {
		t.Errorf("the other server came before our word %d: older %v, %v", at, older, err)
	}
	if last := at == 4; began == last {
		t.Errorf("word %d with the note was said: %v", at, began)
	}
	if !began {
		return
	}
	if older, err := ours.Older(context.Background()); older || err != nil || note.seen != 5 || store.noted != 5 {
		t.Errorf("the other server came before our word %d: later older %v, %v, note %d, ours %d", at, older, err, note.seen, store.noted)
	}
}
