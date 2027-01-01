package creditzero

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/excalibase/provisioning-poc/internal/metrics"
)

const (
	running = "running"
	pausing = "pausing"
	paused  = "paused"
)

// town is a store and the services behind it: a row reads back with what became of its service, and a pause or resume
// takes the service's lease. Several enforcers may work on it at once.
type town struct {
	*fakeStore
	mu     sync.Mutex
	status map[string]string
	leased map[string]bool
	calls  []string
	// stuck holds a pause or resume back once it has begun, until its channel closes.
	stuck map[string]chan struct{}
	// full names the services that find no place, crash those whose pause or resume panics.
	full, crash map[string]bool
	fails       map[string]error
	// ahead runs before a pause asks for its lease, admittedThen between its row and its first step.
	ahead, admittedThen func(id string)
}

func newTown(orgs ...OrgState) *town {
	return &town{fakeStore: newFakeStore(&[]string{}, orgs...), status: map[string]string{}, leased: map[string]bool{},
		stuck: map[string]chan struct{}{}, full: map[string]bool{}, crash: map[string]bool{}, fails: map[string]error{}}
}

// without is what is reserved once the stopped services are gone from it.
func without(held Holdings, stopped map[string]bool) Holdings {
	running := held.Pausable
	held.Pausable = nil
	for _, service := range running {
		if stopped[service.ServiceID] {
			held.CPUMilli -= service.CPUMilli
			held.MemoryBytes -= service.MemoryBytes
			continue
		}
		held.Pausable = append(held.Pausable, service)
	}
	return held
}

func (f *fakeStore) pausedIDs(orgID string) []string {
	var ids []string
	for _, row := range f.paused[orgID] {
		ids = append(ids, row.ServiceID)
	}
	slices.Sort(ids)
	return ids
}

// at0 is an org past its grace; its services are 1000m each and newest last, so all but the oldest have to go.
func (w *town) at0(orgID string, services ...Service) {
	w.orgs = append(w.orgs, OrgState{OrgID: orgID, Tier: "FREE", AtZero: true})
	w.zero[orgID] = epoch.Add(-grace)
	w.holdings[orgID] = holding(1000*int64(len(services)), 1024*int64(len(services)), services...)
}

func (w *town) twoApps(orgID string) {
	w.at0(orgID, service(KindApp, orgID+"-old", 1000, 1024, 2*time.Hour), service(KindApp, orgID+"-new", 1000, 1024, time.Hour))
}

// back is an org with credit again whose services the credit still holds.
func (w *town) back(orgID string, ids ...string) {
	w.orgs = append(w.orgs, OrgState{OrgID: orgID, Tier: "FREE"})
	w.zero[orgID] = epoch.Add(-grace)
	for _, id := range ids {
		w.status[id] = paused
		w.paused[orgID] = append(w.paused[orgID], Paused{Kind: KindDatabase, ProjectID: id, ServiceID: id})
	}
}

func (w *town) is(id string) string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.read(id)
}

func (w *town) read(id string) string {
	if s := w.status[id]; s != "" {
		return s
	}
	return running
}

func (w *town) set(change func()) {
	w.mu.Lock()
	defer w.mu.Unlock()
	change()
}

func (w *town) count(call string) int {
	w.mu.Lock()
	defer w.mu.Unlock()
	n := 0
	for _, c := range w.calls {
		if c == call {
			n++
		}
	}
	return n
}

func (w *town) rowsOf(orgID string) []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.pausedIDs(orgID)
}

func (w *town) Now(ctx context.Context) (time.Time, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.fakeStore.Now(ctx)
}

func (w *town) Orgs(ctx context.Context) ([]OrgState, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.fakeStore.Orgs(ctx)
}

func (w *town) Org(ctx context.Context, orgID string) (OrgState, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.fakeStore.Org(ctx, orgID)
}

func (w *town) MarkZero(ctx context.Context, orgID string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.fakeStore.MarkZero(ctx, orgID)
}

func (w *town) ClearZero(ctx context.Context, orgID string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.fakeStore.ClearZero(ctx, orgID)
}

func (w *town) Holdings(_ context.Context, orgID string) (Holdings, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	held, stopped := w.holdings[orgID], map[string]bool{}
	for _, s := range held.Pausable {
		stopped[s.ServiceID] = w.read(s.ServiceID) != running
		held.Transitioning = held.Transitioning || w.read(s.ServiceID) == pausing
	}
	return without(held, stopped), nil
}

func (w *town) RecordPause(ctx context.Context, orgID string, row Paused) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	_ = w.fakeStore.ForgetPause(ctx, orgID, row)
	return w.fakeStore.RecordPause(ctx, orgID, row)
}

func (w *town) ForgetPause(ctx context.Context, orgID string, row Paused) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.fakeStore.ForgetPause(ctx, orgID, row)
}

func (w *town) Paused(ctx context.Context, orgID string) ([]Paused, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	rows, err := w.fakeStore.Paused(ctx, orgID)
	for i := range rows {
		rows[i].State = map[string]Hold{running: HoldReleased, pausing: HoldBusy, paused: HoldPaused}[w.read(rows[i].ServiceID)]
	}
	return rows, err
}

func (w *town) Pause(_ context.Context, row Paused, admitted func() error) error {
	id := row.ServiceID
	if w.ahead != nil {
		w.ahead(id)
	}
	refusal := w.take(id)
	if refusal != nil {
		return refusal
	}
	defer w.set(func() { w.leased[id] = false })
	if s := w.is(id); s != running {
		return fmt.Errorf("%w: it is %s", ErrNotCredits, s)
	}
	if err := admitted(); err != nil {
		return err
	}
	if w.admittedThen != nil {
		w.admittedThen(id)
	}
	return w.run("pause "+id, id, pausing, paused)
}

func (w *town) Resume(_ context.Context, row Paused) error {
	if err := w.take(row.ServiceID); err != nil {
		return err
	}
	defer w.set(func() { w.leased[row.ServiceID] = false })
	return w.run("resume "+row.ServiceID, row.ServiceID, paused, running)
}

func (w *town) take(id string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.full[id] {
		return ErrNoPlace
	}
	if w.leased[id] {
		return errors.New("the service is in use")
	}
	w.leased[id] = true
	return nil
}

func (w *town) run(call, id, meanwhile, then string) error {
	w.mu.Lock()
	w.calls = append(w.calls, call)
	w.status[id] = meanwhile
	stuck, crash, err := w.stuck[id], w.crash[id], w.fails[id]
	w.mu.Unlock()
	if stuck != nil {
		<-stuck
	}
	if crash {
		panic("a step broke")
	}
	w.set(func() {
		if w.status[id] = then; err != nil {
			w.status[id] = running
		}
	})
	return err
}

// hang keeps a service's pause or resume from ending until the returned func runs.
func (w *town) hang(t *testing.T, id string) func() {
	end := make(chan struct{})
	w.stuck[id] = end
	free := sync.OnceFunc(func() { close(end) })
	t.Cleanup(free)
	return free
}

// sideBySide gives an enforcer its turns and a wait a test can sit out.
func sideBySide(e *Enforcer, turns int) *Enforcer {
	e.turnWait = 500 * time.Millisecond
	return e.WithTurns(turns)
}

func (w *town) leading() *Enforcer { return sideBySide(New(w, w, freeAllowance, grace), 2) }

// passes runs n passes, each of which must end although a service may hang.
func passes(t *testing.T, e *Enforcer, n int) {
	t.Helper()
	for range n {
		ended := make(chan struct{})
		go func() { defer close(ended); _ = e.Pass(context.Background()) }()
		select {
		case <-ended:
		case <-time.After(5 * time.Second):
			t.Fatal("the pass is held up")
		}
	}
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(5 * time.Second); !ok(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal(what)
		}
	}
}

func TestCreditPassReachesTheNextOrgBehindAFullOne(t *testing.T) {
	for _, way := range []string{"its pause hangs", "its resume hangs"} {
		t.Run(way, func(t *testing.T) {
			w := newTown()
			if way == "its pause hangs" {
				w.twoApps("a")
			} else {
				w.back("a", "a-new")
			}
			w.twoApps("b")
			w.back("c", "c-db")
			w.hang(t, "a-new")
			passes(t, w.leading(), 1)
			if w.is("b-new") != paused || w.is("c-db") != running {
				t.Errorf("behind the first customer: b-new is %s, c-db is %s", w.is("b-new"), w.is("c-db"))
			}
		})
	}
}

func TestNoFreePlaceIsNotAFailedPause(t *testing.T) {
	failed := func() float64 { return testutil.ToFloat64(metrics.CreditMeterEvents(metrics.CreditMeterPauseFailed)) }
	before := failed()
	w := newTown()
	w.twoApps("a")
	w.full["a-new"] = true
	e := w.leading()
	for range 10 {
		if err := e.Pass(context.Background()); err != nil {
			t.Fatalf("no free place is no failure: %v", err)
		}
		w.now = w.now.Add(time.Hour)
	}
	if w.is("a-old") != running {
		t.Error("the older service was paused instead")
	}
	if rows := w.rowsOf("a"); len(rows) != 0 {
		t.Errorf("rows of services nothing was done to: %v", rows)
	}
	w.full["a-new"] = false
	w.now = w.now.Add(time.Minute)
	passes(t, e, 1)
	if w.is("a-new") != paused || failed() != before {
		t.Errorf("a minute after a place is free it is %s; %v failures counted", w.is("a-new"), failed()-before)
	}
}

// A place that is missed only after the row was written leaves no row either.
func TestNoFreePlaceAfterTheRowWasWrittenLeavesNoRow(t *testing.T) {
	w := newTown()
	w.twoApps("a")
	w.fails["a-new"] = ErrNoPlace
	passes(t, w.leading(), 1)
	if rows := w.rowsOf("a"); len(rows) != 0 || w.is("a-old") != running {
		t.Errorf("rows %v, the older one is %s", rows, w.is("a-old"))
	}
}

func TestNoFreePlaceForAResumeKeepsItsRow(t *testing.T) {
	w := newTown()
	w.back("a", "a-1", "a-2")
	w.full["a-1"] = true
	e := w.leading()
	if err := e.Pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := w.rowsOf("a"); !slices.Equal(got, []string{"a-1"}) || w.is("a-2") != running {
		t.Fatalf("left to resume: %v, a-2 is %s", got, w.is("a-2"))
	}
	w.full["a-1"] = false
	passes(t, e, 1)
	if w.is("a-1") != running || len(w.rowsOf("a")) != 0 {
		t.Errorf("a-1 is %s", w.is("a-1"))
	}
}

func TestDatabaseThatNeverAnswersHoldsOnlyItsOrg(t *testing.T) {
	w := newTown()
	w.twoApps("a")
	w.twoApps("b")
	w.back("c", "c-db")
	free := w.hang(t, "a-new")
	e := w.leading()
	passes(t, e, 1)
	for range 5 {
		w.set(func() {
			w.now = w.now.Add(time.Hour)
			w.holdings["a"] = holding(3000, 3072, w.holdings["a"].Pausable...)
		})
		passes(t, e, 1)
	}
	if w.count("pause a-new") != 1 || w.is("a-old") != running {
		t.Errorf("a second turn for the same customer: %v", w.calls)
	}
	if w.is("b-new") != paused || w.is("c-db") != running {
		t.Errorf("the others: %v", w.calls)
	}
	w.set(func() { w.holdings["a"] = holding(2000, 2048, w.holdings["a"].Pausable...) })
	free()
	eventually(t, "its pause never ended", func() bool { return w.is("a-new") == paused })
	passes(t, e, 2)
	if w.is("a-old") != running || w.count("pause a-new") != 1 {
		t.Errorf("one was enough: %v", w.calls)
	}
}

// Between the row and the first step the service still runs. Another look at the rows must not take that one for stale,
// and a server lost in the middle leaves it to the next.
func TestCreditPauseCutOffKeepsItsRow(t *testing.T) {
	w := newTown()
	w.twoApps("a")
	reached, goOn := make(chan struct{}), make(chan struct{})
	w.admittedThen = func(string) { close(reached); <-goOn }
	free := w.hang(t, "a-new")
	e := w.leading()
	passes(t, e, 1)
	<-reached
	passes(t, e, 1)
	if got := w.rowsOf("a"); !slices.Equal(got, []string{"a-new"}) {
		t.Errorf("the row was dropped while its pause began: %v", got)
	}
	close(goOn)
	eventually(t, "the pause never began", func() bool { return w.is("a-new") == pausing })
	next := w.leading() // the first server is lost here
	passes(t, next, 1)
	if got := w.rowsOf("a"); !slices.Equal(got, []string{"a-new"}) || w.is("a-old") != running {
		t.Fatalf("rows %v, the older one is %s", got, w.is("a-old"))
	}
	free()
	eventually(t, "the pause never ended", func() bool { return w.is("a-new") == paused })
	w.set(func() { w.orgs[0].AtZero = false; delete(w.stuck, "a-new") })
	passes(t, next, 1)
	if w.is("a-new") != running || len(w.rowsOf("a")) != 0 {
		t.Errorf("it paid again: %s, rows %v", w.is("a-new"), w.rowsOf("a"))
	}
}

// Another server that led for a moment dropped the row in the moment before the service stopped.
func TestARowDroppedByAnotherLeaderIsWrittenAgain(t *testing.T) {
	w := newTown()
	w.twoApps("a")
	w.admittedThen = func(string) { _, _ = w.leading().dropStaleRows(context.Background(), "a") }
	passes(t, w.leading(), 1)
	if got := w.rowsOf("a"); !slices.Equal(got, []string{"a-new"}) {
		t.Fatalf("a service nobody would bring back: %v", got)
	}
}

func TestCrashInOneOrgLeavesTheOthers(t *testing.T) {
	w := newTown()
	w.twoApps("a")
	w.back("b", "b-db")
	w.twoApps("c")
	w.crash["a-new"], w.crash["b-db"] = true, true
	e := sideBySide(New(w, w, freeAllowance, grace), 1)
	err := e.Pass(context.Background())
	if err == nil || strings.Count(err.Error(), "a step broke") != 2 {
		t.Errorf("the crashes are reported: %v", err)
	}
	if w.is("c-new") != paused || w.is("a-old") != running {
		t.Errorf("c-new is %s, a-old is %s", w.is("c-new"), w.is("a-old"))
	}
	w.crash = map[string]bool{}
	passes(t, e, 1)
	if w.is("b-db") != running {
		t.Error("the customer whose turn crashed never got another")
	}
}

// Two servers lead for a moment and pick the same service. The second finds it paused, and must neither go on to the
// older one nor forget the row that brings it back.
func TestTwoLeadersPauseOnce(t *testing.T) {
	w := newTown()
	w.twoApps("a")
	first, second := w.leading(), w.leading()
	w.ahead = func(string) {
		w.ahead = nil
		if err := first.Pass(context.Background()); err != nil {
			t.Error(err)
		}
	}
	if err := second.Pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	if w.is("a-old") != running || w.is("a-new") != paused {
		t.Errorf("old is %s, new is %s", w.is("a-old"), w.is("a-new"))
	}
	if got := w.rowsOf("a"); !slices.Equal(got, []string{"a-new"}) {
		t.Errorf("the row that brings it back: %v", got)
	}
}

// A pause that changed nothing forgets its row only while the service runs: paused, or being paused, it is another's.
func TestTheRowOfAPausedServiceIsNeverForgotten(t *testing.T) {
	for state, want := range map[string]int{running: 0, pausing: 1, paused: 1} {
		w := newTown()
		w.twoApps("a")
		row := service(KindApp, "a-new", 1000, 1024, 0).row()
		_ = w.RecordPause(context.Background(), "a", row)
		w.status["a-new"] = state
		if err := w.leading().settleRow(context.Background(), "a", row, true); err != nil || len(w.rowsOf("a")) != want {
			t.Errorf("%s: %d rows, want %d (%v)", state, len(w.rowsOf("a")), want, err)
		}
	}
}

// The room an org needs is read again after each pause: what its owner stops meanwhile spares the older service.
func TestNewestFirstStaysInsideAnOrg(t *testing.T) {
	w := newTown()
	w.at0("a", service(KindApp, "oldest", 1000, 1024, 4*time.Hour), service(KindApp, "older", 1000, 1024, 3*time.Hour),
		service(KindApp, "newer", 1000, 1024, 2*time.Hour), service(KindApp, "newest", 1000, 1024, time.Hour))
	w.at0("b", service(KindApp, "b-1", 1000, 1024, 3*time.Hour), service(KindApp, "b-2", 1000, 1024, 2*time.Hour),
		service(KindApp, "b-3", 1000, 1024, time.Hour))
	w.admittedThen = func(id string) {
		if id == "newest" {
			w.set(func() { w.status["older"] = paused }) // its owner's own click
		}
	}
	passes(t, w.leading(), 1)
	if w.is("newest") != paused || w.is("newer") != paused || w.is("oldest") != running {
		t.Errorf("the oldest one fits and is %s: %v", w.is("oldest"), w.calls)
	}
	var b []string
	for _, call := range w.calls {
		if strings.HasPrefix(call, "pause b-") {
			b = append(b, call)
		}
	}
	if !slices.Equal(b, []string{"pause b-3", "pause b-2"}) {
		t.Errorf("newest first: %v", b)
	}
}

func TestOrgWithNothingToPause(t *testing.T) {
	w := newTown()
	w.at0("a", service(KindApp, "a-1", 1000, 1024, time.Hour))
	w.at0("b")
	w.twoApps("c")
	if err := w.leading().Pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(w.calls, []string{"pause c-new"}) {
		t.Errorf("%v", w.calls)
	}
}

func TestCreditPassTakesAppsAndDatabases(t *testing.T) {
	w := newTown()
	w.at0("a", service(KindDatabase, "a-db", 1000, 1024, 2*time.Hour), service(KindApp, "a-app", 1000, 1024, time.Hour))
	w.at0("b", service(KindApp, "b-app", 1000, 1024, 2*time.Hour), service(KindDatabase, "b-db", 1000, 1024, time.Hour))
	e := w.leading()
	passes(t, e, 1)
	if w.is("a-app") != paused || w.is("b-db") != paused || w.is("a-db") != running || w.is("b-app") != running {
		t.Fatalf("%v", w.calls)
	}
	w.orgs[0].AtZero, w.orgs[1].AtZero = false, false
	passes(t, e, 1)
	if w.is("a-app") != running || w.is("b-db") != running || len(w.rowsOf("a"))+len(w.rowsOf("b")) != 0 {
		t.Errorf("they paid again: %v", w.calls)
	}
}

func TestSuspendedOwnerStaysOutOfTheCreditPass(t *testing.T) {
	w := newTown()
	w.twoApps("a")
	w.back("b", "b-db")
	w.orgs[0].OwnerSuspended, w.orgs[1].OwnerSuspended = true, true
	passes(t, w.leading(), 2)
	if len(w.calls) != 0 || len(w.rowsOf("b")) != 1 {
		t.Errorf("%v, rows %v", w.calls, w.rowsOf("b"))
	}
}

func TestCreditBackWhileItsPauseRuns(t *testing.T) {
	w := newTown()
	w.at0("a", service(KindApp, "a-1", 1000, 1024, 3*time.Hour), service(KindApp, "a-2", 1000, 1024, 2*time.Hour), service(KindApp, "a-3", 1000, 1024, time.Hour))
	free := w.hang(t, "a-3")
	e := w.leading()
	passes(t, e, 1)
	w.set(func() { w.orgs[0].AtZero = false })
	passes(t, e, 1)
	w.set(func() { delete(w.stuck, "a-3") })
	free()
	eventually(t, "its pause never ended", func() bool { return w.is("a-3") == paused })
	passes(t, e, 2)
	if w.is("a-3") != running || w.count("pause a-2") != 0 || len(w.rowsOf("a")) != 0 {
		t.Errorf("a-3 is %s: %v", w.is("a-3"), w.calls)
	}
}

func TestAnOrgStillAtWorkGetsNoSecondTurn(t *testing.T) {
	w := newTown()
	w.back("a", "a-db")
	w.hang(t, "a-db")
	e := w.leading()
	for range 3 {
		if err := e.Pass(context.Background()); err != nil {
			t.Fatalf("a second turn ran into the first: %v", err)
		}
	}
}

// Grace periods and rows without a job are kept up for everybody in every pass, also when no turn is free.
func TestTheBooksAreKeptWhileEveryTurnIsTaken(t *testing.T) {
	w := newTown()
	for _, org := range []string{"a", "b"} {
		w.back(org, org+"-db")
		w.hang(t, org+"-db")
	}
	w.orgs = append(w.orgs, OrgState{OrgID: "c", Tier: "FREE", AtZero: true}, OrgState{OrgID: "d", Tier: "FREE"})
	w.zero["d"] = epoch.Add(-time.Hour)
	w.twoApps("e")
	e := w.leading()
	passes(t, e, 1)
	w.set(func() { w.paused["e"] = []Paused{{Kind: KindApp, ProjectID: "gone", ServiceID: "gone"}} })
	passes(t, e, 1)
	w.mu.Lock()
	defer w.mu.Unlock()
	if _, marked := w.zero["c"]; !marked {
		t.Error("c just ran out and its grace did not start")
	}
	if _, marked := w.zero["d"]; marked || len(w.paused["e"]) != 0 {
		t.Errorf("d paid and is still marked=%v; rows of e: %v", marked, w.paused["e"])
	}
}

func TestEveryOrgGetsItsTurnHoweverSlowTheOthersAre(t *testing.T) {
	w := newTown()
	for i := range 6 {
		w.twoApps(fmt.Sprint(i))
		w.fails[fmt.Sprint(i)+"-new"] = errors.New("pods remain")
	}
	w.admittedThen = func(string) { time.Sleep(80 * time.Millisecond) }
	e := sideBySide(New(w, w, freeAllowance, grace), 1)
	e.turnWait = 100 * time.Millisecond
	for range 12 {
		passes(t, e, 1)
		w.set(func() { w.now = w.now.Add(2 * time.Hour) })
	}
	for i := range 6 {
		if w.count(fmt.Sprintf("pause %d-new", i)) == 0 {
			t.Errorf("customer %d was never reached: %v", i, w.calls)
		}
	}
}

type leader func() bool

func (l leader) IsLeader(context.Context) (bool, error) { return l(), nil }

// A turn outlives its pass. Once another server leads, or credit is switched the other way, it does no further step.
func TestATurnStopsWhenItsServerNoLongerLeadsOrTheSwitchTurns(t *testing.T) {
	for _, tc := range []struct{ change, work string }{{"lead", "pause"}, {"lead", "resume"}, {"switch", "pause"}, {"switch", "resume"}} {
		t.Run(tc.change+" "+tc.work, func(t *testing.T) {
			w := newTown()
			leads, metered := true, tc.work == "pause"
			turn := func() {
				if tc.change == "lead" {
					leads = false
				} else {
					metered = !metered
				}
			}
			w.at0("a", service(KindApp, "a-1", 1000, 1024, 3*time.Hour), service(KindApp, "a-2", 1000, 1024, 2*time.Hour), service(KindApp, "a-3", 1000, 1024, time.Hour))
			first, second := "a-3", "a-2"
			if tc.work == "resume" {
				w.back("b", "b-1", "b-2")
				w.orgs, first, second = w.orgs[1:], "b-1", "b-2"
				w.orgs[0].AtZero = true
			}
			free := w.hang(t, first)
			ask := func(of *bool) func() bool { return func() bool { w.mu.Lock(); defer w.mu.Unlock(); return *of } }
			on := ask(&metered)
			w.leading().Tick(context.Background(), leader(ask(&leads)), func(context.Context) bool { return on() })
			w.set(turn)
			free()
			eventually(t, "the first step never ended", func() bool { return w.is(first) != w.meanwhile(tc.work) })
			time.Sleep(50 * time.Millisecond)
			if w.count(tc.work+" "+first) != 1 || w.count(tc.work+" "+second) != 0 {
				t.Errorf("it went on: %v", w.calls)
			}
		})
	}
}

// meanwhile is what a service reads while the step runs.
func (w *town) meanwhile(work string) string {
	if work == "pause" {
		return pausing
	}
	return paused
}

// The lead is lost while the pause waits for the service: nothing is paused.
func TestALeadLostBeforeTheLeasePausesNothing(t *testing.T) {
	w := newTown()
	w.twoApps("a")
	leads := true
	w.ahead = func(string) { leads = false }
	w.leading().Tick(context.Background(), leader(func() bool { return leads }), func(context.Context) bool { return true })
	if len(w.calls) != 0 || len(w.rowsOf("a")) != 0 {
		t.Errorf("%v, rows %v", w.calls, w.rowsOf("a"))
	}
}

func TestSwitchingCreditOffGoesAroundAHungCustomer(t *testing.T) {
	w := newTown()
	w.back("a", "a-db")
	w.back("b", "b-db")
	w.orgs[0].AtZero, w.orgs[1].AtZero = true, true
	w.hang(t, "a-db")
	e := w.leading()
	ended := make(chan error, 1)
	go func() { ended <- errors.Join(e.ReleaseAll(context.Background()), e.ReleaseAll(context.Background())) }()
	select {
	case err := <-ended:
		if err != nil || w.is("b-db") != running || w.count("resume a-db") != 1 {
			t.Errorf("%v, b-db is %s: %v", err, w.is("b-db"), w.calls)
		}
	case <-time.After(5 * time.Second):
		t.Error("held up")
	}
}

// The second customer's credit is used up again, or its owner is suspended, while it waits for the only turn.
func TestAnOrgThatWaitedIsReadAgainBeforeAResume(t *testing.T) {
	for name, change := range map[string]func(*OrgState){
		"no credit again": func(o *OrgState) { o.AtZero = true },
		"owner suspended": func(o *OrgState) { o.OwnerSuspended = true },
	} {
		w := newTown()
		w.back("a", "a-db")
		w.back("b", "b-db")
		free := w.hang(t, "a-db")
		e := sideBySide(New(w, w, freeAllowance, grace), 1)
		go func() {
			for w.count("resume a-db") == 0 {
				time.Sleep(time.Millisecond)
			}
			w.set(func() { change(&w.orgs[1]) })
			free()
		}()
		passes(t, e, 1)
		if w.is("a-db") != running || w.count("resume b-db") != 0 || len(w.rowsOf("b")) != 1 {
			t.Errorf("%s: %v, rows %v", name, w.calls, w.rowsOf("b"))
		}
	}
}

// The turns share what they remember of failures; run with -race.
func TestManyOrgsThatFailSideBySideAreEachRemembered(t *testing.T) {
	w := newTown()
	for i := range 20 {
		w.twoApps(fmt.Sprint(i))
		w.fails[fmt.Sprint(i)+"-new"] = errors.New("pods remain")
	}
	e := sideBySide(New(w, w, freeAllowance, grace), 3)
	passes(t, e, 1)
	if len(e.backoff) != 20 {
		t.Errorf("%d of 20 failures remembered", len(e.backoff))
	}
}
