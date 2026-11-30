package egresscap

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/behaviour"
	"github.com/excalibase/provisioning-poc/internal/config"
)

var (
	nov = time.Date(2026, 11, 17, 10, 0, 0, 0, time.UTC)
	dec = time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
)

type fakeUsage struct {
	bytes map[string]float64
	err   error
	asked []time.Time
	tiers [][]string
}

func (u *fakeUsage) MonthTxBytesByOwner(_ context.Context, month time.Time, tiers []string) (map[string]float64, error) {
	u.asked = append(u.asked, month)
	u.tiers = append(u.tiers, tiers)
	return u.bytes, u.err
}

type fakeDirectory struct {
	projects map[string]behaviour.Subject
	err      error
}

func (d fakeDirectory) ReviewDirectory(context.Context) ([]behaviour.Subject, map[string]behaviour.Subject, error) {
	return nil, d.projects, d.err
}

type fakeLedger struct {
	mu       sync.Mutex
	caps     map[string]Cap
	notified map[string]bool
	attempts map[string][]time.Time
	gaveUp   map[string]bool
	pruned   []time.Time
}

func newLedger() *fakeLedger {
	return &fakeLedger{caps: map[string]Cap{}, notified: map[string]bool{}, attempts: map[string][]time.Time{}, gaveUp: map[string]bool{}}
}

func (l *fakeLedger) RecordCap(_ context.Context, c Cap) (bool, error) {
	if _, ok := l.caps[c.OwnerID]; ok {
		return false, nil
	}
	l.caps[c.OwnerID] = c
	return true, nil
}

func (l *fakeLedger) UnnotifiedCaps(_ context.Context, month time.Time) ([]Cap, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []Cap
	for owner, c := range l.caps {
		if c.Month.Equal(month) && !l.notified[owner] && !l.gaveUp[owner] {
			c.Attempts = len(l.attempts[owner])
			if c.Attempts > 0 {
				c.LastAttempt = l.attempts[owner][c.Attempts-1]
			}
			out = append(out, c)
		}
	}
	return out, nil
}

func (l *fakeLedger) RecordNoticeAttempt(_ context.Context, ownerID string, _, at time.Time, sent, giveUp bool) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.attempts[ownerID] = append(l.attempts[ownerID], at)
	if sent {
		l.notified[ownerID] = true
	}
	if giveUp {
		l.gaveUp[ownerID] = true
	}
	return nil
}

func (l *fakeLedger) isNotified(owner string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.notified[owner]
}

func (l *fakeLedger) PruneCaps(_ context.Context, before time.Time) error {
	l.pruned = append(l.pruned, before)
	return nil
}

type fakeReviews struct {
	findings []behaviour.Finding
	err      error
}

func (r *fakeReviews) RecordFinding(_ context.Context, f behaviour.Finding, _ time.Time, _ behaviour.Rules) (behaviour.Outcome, error) {
	r.findings = append(r.findings, f)
	return behaviour.OutcomeOpened, r.err
}

type fakeNotifier struct {
	notices []Notice
	err     error
}

func (n *fakeNotifier) OverCap(_ context.Context, notice Notice) error {
	n.notices = append(n.notices, notice)
	return n.err
}

type rig struct {
	usage    *fakeUsage
	ledger   *fakeLedger
	reviews  *fakeReviews
	notifier *fakeNotifier
	changes  int
	clock    time.Time
	enforcer *Enforcer
}

var limits = config.FreeLimitsConfig{
	FreeCap:       config.EgressCap{MonthlyBytes: 1000, ThrottleBitsPerSecond: 64_000},
	StandardCap:   config.EgressCap{MonthlyBytes: 5000, ThrottleBitsPerSecond: 1_000_000},
	CapCheckEvery: 5 * time.Minute, CapMailMaxAttempts: 3, CapMailBackoff: 10 * time.Minute,
}

func project(id, tier string) behaviour.Subject { return projectOf(id, "u-"+id, tier) }

func projectOf(id, owner, tier string) behaviour.Subject {
	return behaviour.Subject{OwnerID: owner, OrgID: "o-" + id, ProjectID: id, ProjectName: "Shop " + id, Tier: tier}
}

func newRig(usage map[string]float64, projects ...behaviour.Subject) *rig {
	directory := map[string]behaviour.Subject{}
	for _, p := range projects {
		directory[p.ProjectID] = p
	}
	r := &rig{usage: &fakeUsage{bytes: usage}, ledger: newLedger(), reviews: &fakeReviews{}, notifier: &fakeNotifier{}, clock: nov}
	r.enforcer = NewEnforcer(Deps{
		Usage: r.usage, Directory: fakeDirectory{projects: directory}, Ledger: r.ledger, Reviews: r.reviews, Notifier: r.notifier,
		OnChange: func() { r.changes++ },
	}, limits, behaviour.Rules{MuteDays: 14, GrowthFactor: 2})
	r.enforcer.now = func() time.Time { return r.clock }
	r.enforcer.async = false
	return r
}

func (r *rig) pass() { r.enforcer.Sample(context.Background()) }

func TestAProjectUnderItsCapIsLeftAlone(t *testing.T) {
	r := newRig(map[string]float64{"u-p1": 999}, project("p1", "free"))
	r.pass()
	if len(r.ledger.caps) != 0 || len(r.reviews.findings) != 0 || len(r.notifier.notices) != 0 || r.changes != 0 {
		t.Errorf("nothing may happen under the cap: %+v %+v %+v %d", r.ledger.caps, r.reviews.findings, r.notifier.notices, r.changes)
	}
}

func TestAProjectAtItsCapIsOverIt(t *testing.T) {
	r := newRig(map[string]float64{"u-p1": 1000}, project("p1", "free"))
	r.pass()
	if _, ok := r.ledger.caps["u-p1"]; !ok {
		t.Fatal("exactly the allowance counts as passing it")
	}
}

func TestPassingTheCapRecordsThrottlesReviewsAndTellsTheOwnerOnce(t *testing.T) {
	r := newRig(map[string]float64{"u-p1": 2500}, project("p1", "free"))
	r.pass()
	got, ok := r.ledger.caps["u-p1"]
	wantMonth := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	if !ok || !got.Month.Equal(wantMonth) || got.OwnerID != "u-p1" || got.TxBytes != 2500 || got.CapBytes != 1000 || got.ThrottleBps != 64_000 {
		t.Fatalf("ledger %+v", got)
	}
	if len(r.reviews.findings) != 1 {
		t.Fatalf("findings %+v", r.reviews.findings)
	}
	f := r.reviews.findings[0]
	if f.Signal != behaviour.SignalMonthlyEgressCap || f.OwnerID != "u-p1" || f.ProjectID != "p1" || f.AppID != "" || f.Tier != "free" ||
		f.Magnitude != 250 || f.Evidence["txBytes"] != 2500 || f.Evidence["capBytes"] != 1000 || f.Evidence["percentOfCap"] != 250 || f.Evidence["throttleBps"] != 64_000 {
		t.Errorf("finding %+v", f)
	}
	if !behaviour.ValidEvidence(f.Evidence) {
		t.Errorf("the store refuses this evidence: %v", f.Evidence)
	}
	if len(r.notifier.notices) != 1 || r.notifier.notices[0].OwnerID != "u-p1" || r.notifier.notices[0].CapBytes != 1000 || r.notifier.notices[0].ThrottleBps != 64_000 ||
		!r.notifier.notices[0].ResetsAt.Equal(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)) {
		t.Errorf("notices %+v", r.notifier.notices)
	}
	if r.changes != 1 {
		t.Errorf("the sweeper must be asked to apply the throttle: %d", r.changes)
	}
}

func TestARepeatPassRefreshesTheReviewButNeitherMailsNorSweepsAgain(t *testing.T) {
	r := newRig(map[string]float64{"u-p1": 2500}, project("p1", "free"))
	r.pass()
	r.clock = r.clock.Add(10 * time.Minute)
	r.usage.bytes["u-p1"] = 3000
	r.pass()
	if len(r.reviews.findings) != 2 || r.reviews.findings[1].Evidence["txBytes"] != 3000 {
		t.Errorf("the open review is refreshed with the new total: %+v", r.reviews.findings)
	}
	if len(r.notifier.notices) != 1 || r.changes != 1 {
		t.Errorf("one mail, one sweep: %d %d", len(r.notifier.notices), r.changes)
	}
}

func TestAFailedMailIsTriedAgainNextPass(t *testing.T) {
	r := newRig(map[string]float64{"u-p1": 2500}, project("p1", "free"))
	r.notifier.err = errors.New("smtp down")
	r.pass()
	if r.ledger.notified["u-p1"] {
		t.Fatal("a failed mail is not recorded as sent")
	}
	r.notifier.err = nil
	r.clock = r.clock.Add(10 * time.Minute)
	r.pass()
	if !r.ledger.notified["u-p1"] || len(r.notifier.notices) != 2 {
		t.Errorf("retried: notified=%v notices=%d", r.ledger.notified["u-p1"], len(r.notifier.notices))
	}
	r.clock = r.clock.Add(10 * time.Minute)
	r.pass()
	if len(r.notifier.notices) != 2 {
		t.Errorf("not mailed a third time: %d", len(r.notifier.notices))
	}
}

func TestWithoutAMailerTheCapStillThrottlesAndReviews(t *testing.T) {
	r := newRig(map[string]float64{"u-p1": 2500}, project("p1", "free"))
	r.enforcer.deps.Notifier = nil
	r.pass()
	if len(r.ledger.caps) != 1 || len(r.reviews.findings) != 1 || r.changes != 1 {
		t.Errorf("%+v %+v %d", r.ledger.caps, r.reviews.findings, r.changes)
	}
}

func TestEachTierIsJudgedOnItsOwnCapAndEnterpriseOnNone(t *testing.T) {
	r := newRig(map[string]float64{"u-free": 1500, "u-std": 1500, "u-std-over": 6000, "u-ent": 1e12, "u-none": 1e12},
		project("free", "free"), project("std", "standard"), project("std-over", "standard"), project("ent", "enterprise"))
	r.pass()
	if _, ok := r.ledger.caps["u-free"]; !ok {
		t.Error("free over 1000")
	}
	if _, ok := r.ledger.caps["u-std"]; ok {
		t.Error("standard has a 5000 cap")
	}
	if c, ok := r.ledger.caps["u-std-over"]; !ok || c.CapBytes != 5000 || c.ThrottleBps != 1_000_000 {
		t.Errorf("standard over 5000: %+v", c)
	}
	if _, ok := r.ledger.caps["u-ent"]; ok {
		t.Error("enterprise has no cap")
	}
	if _, ok := r.ledger.caps["u-none"]; ok {
		t.Error("a project outside the directory (deleted) is not judged")
	}
}

func TestAnUnknownTierGetsTheFreeCap(t *testing.T) {
	r := newRig(map[string]float64{"u-p1": 1500}, project("p1", ""))
	r.pass()
	if _, ok := r.ledger.caps["u-p1"]; !ok {
		t.Error("an unreadable tier must never run uncapped")
	}
}

func TestAPlanWithoutAMonthlyCapOrThrottleIsNotJudged(t *testing.T) {
	r := newRig(map[string]float64{"u-a": 1e12, "u-b": 1e12}, project("a", "free"), project("b", "standard"))
	r.enforcer.limits = config.FreeLimitsConfig{
		FreeCap:     config.EgressCap{MonthlyBytes: 1000},
		StandardCap: config.EgressCap{ThrottleBitsPerSecond: 5},
	}
	r.pass()
	if len(r.ledger.caps) != 0 {
		t.Errorf("no throttle rate or no allowance means nothing to enforce: %+v", r.ledger.caps)
	}
}

func TestAReadFailureChangesNothing(t *testing.T) {
	r := newRig(map[string]float64{"u-p1": 2500}, project("p1", "free"))
	r.usage.err = errors.New("db down")
	r.pass()
	r2 := newRig(map[string]float64{"u-p1": 2500}, project("p1", "free"))
	r2.enforcer.deps.Directory = fakeDirectory{err: errors.New("db down")}
	r2.pass()
	if len(r.ledger.caps)+len(r2.ledger.caps) != 0 || r.changes+r2.changes != 0 {
		t.Error("a failed read must not throttle anyone")
	}
}

func TestItLooksOnlyOnceEveryInterval(t *testing.T) {
	r := newRig(map[string]float64{"u-p1": 1}, project("p1", "free"))
	r.pass()
	r.clock = r.clock.Add(4 * time.Minute)
	r.pass()
	if len(r.usage.asked) != 1 {
		t.Errorf("looked %d times within the interval", len(r.usage.asked))
	}
	r.clock = r.clock.Add(time.Minute)
	r.pass()
	if len(r.usage.asked) != 2 {
		t.Errorf("looked %d times, want 2 after the interval", len(r.usage.asked))
	}
	if want := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC); !r.usage.asked[0].Equal(want) {
		t.Errorf("usage is read for the month from %v, got %v", want, r.usage.asked[0])
	}
}

func TestANewMonthAsksTheSweeperToLiftLastMonthsThrottles(t *testing.T) {
	r := newRig(map[string]float64{"u-p1": 2500}, project("p1", "free"))
	r.pass()
	r.clock = nov.Add(time.Hour)
	r.pass()
	before := r.changes
	r.usage.bytes["u-p1"] = 10
	r.clock = dec
	r.pass()
	if r.changes != before+1 {
		t.Errorf("rollover must request one sweep: %d -> %d", before, r.changes)
	}
	r.clock = dec.Add(time.Hour)
	r.pass()
	if r.changes != before+1 {
		t.Errorf("only once: %d", r.changes)
	}
	if len(r.ledger.caps) != 1 {
		t.Errorf("no new cap in the new month: %+v", r.ledger.caps)
	}
}

func TestOldCapsArePruned(t *testing.T) {
	r := newRig(map[string]float64{}, project("p1", "free"))
	r.pass()
	want := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)
	if len(r.ledger.pruned) != 1 || !r.ledger.pruned[0].Equal(want) {
		t.Errorf("pruned %v, want months before %v", r.ledger.pruned, want)
	}
}

func TestAReviewFailureDoesNotStopTheThrottle(t *testing.T) {
	r := newRig(map[string]float64{"u-p1": 2500}, project("p1", "free"))
	r.reviews.err = errors.New("db down")
	r.pass()
	if _, ok := r.ledger.caps["u-p1"]; !ok || r.changes != 1 {
		t.Error("the throttle comes first; the review is evidence")
	}
}

func TestTheMailSaysWhenTheNextMonthStartsInALongMonth(t *testing.T) {
	r := newRig(map[string]float64{"u-p1": 2500}, project("p1", "free"))
	r.clock = time.Date(2026, 12, 10, 8, 0, 0, 0, time.UTC)
	r.pass()
	if got, want := r.notifier.notices[0].ResetsAt, time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC); !got.Equal(want) {
		t.Errorf("resets at %v, want %v", got, want)
	}
}

func TestAnOwnersProjectsShareOneAllowanceSoANewProjectGivesNoFreshOne(t *testing.T) {
	r := newRig(map[string]float64{"u-1": 2500},
		projectOf("old", "u-1", "free"), projectOf("fresh", "u-1", "free"), projectOf("other", "u-2", "free"))
	r.pass()
	if len(r.ledger.caps) != 1 {
		t.Fatalf("one owner, one cap: %+v", r.ledger.caps)
	}
	c := r.ledger.caps["u-1"]
	if c.ProjectID != "fresh" || c.TxBytes != 2500 {
		t.Errorf("recorded against the owner, named by its first project: %+v", c)
	}
	if len(r.reviews.findings) != 1 || r.reviews.findings[0].OwnerID != "u-1" || r.reviews.findings[0].AppID != "" {
		t.Errorf("one review row for the owner: %+v", r.reviews.findings)
	}
	if len(r.notifier.notices) != 1 {
		t.Errorf("one mail for the owner: %d", len(r.notifier.notices))
	}
}

func TestAnOwnerIsJudgedOnTheStrictestCapOfItsProjects(t *testing.T) {
	r := newRig(map[string]float64{"u-1": 1500}, projectOf("a", "u-1", "standard"), projectOf("b", "u-1", "free"), projectOf("c", "u-1", "enterprise"))
	r.pass()
	c, ok := r.ledger.caps["u-1"]
	if !ok || c.CapBytes != 1000 || c.ThrottleBps != 64_000 {
		t.Errorf("the Free cap (1000) is the strictest: %+v", c)
	}
}

func TestAnOwnerWithNoCappedPlanIsNeverJudged(t *testing.T) {
	r := newRig(map[string]float64{"u-1": 1e12}, projectOf("a", "u-1", "enterprise"))
	r.pass()
	if len(r.ledger.caps) != 0 {
		t.Errorf("%+v", r.ledger.caps)
	}
}

func (r *rig) later(d time.Duration) { r.clock = r.clock.Add(d); r.pass() }

func TestAFailedMailWaitsLongerEachTimeAndStopsAtTheLimit(t *testing.T) {
	r := newRig(map[string]float64{"u-p1": 2500}, project("p1", "free"))
	r.notifier.err = errors.New("smtp down")
	r.pass() // attempt 1
	r.later(5 * time.Minute)
	if len(r.notifier.notices) != 1 {
		t.Fatalf("inside the first backoff (10 min): %d attempts", len(r.notifier.notices))
	}
	r.later(5 * time.Minute) // 10 min after attempt 1: attempt 2
	if len(r.notifier.notices) != 2 {
		t.Fatalf("after the first backoff: %d attempts", len(r.notifier.notices))
	}
	r.later(10 * time.Minute)
	if len(r.notifier.notices) != 2 {
		t.Fatalf("the second wait is 20 min: %d attempts", len(r.notifier.notices))
	}
	r.later(10 * time.Minute) // attempt 3, the last
	r.later(24 * time.Hour)
	if len(r.notifier.notices) != 3 {
		t.Errorf("three attempts and no more: %d", len(r.notifier.notices))
	}
}

func TestAnOwnerWithNoAddressIsGivenUpOnAtOnce(t *testing.T) {
	r := newRig(map[string]float64{"u-p1": 2500}, project("p1", "free"))
	r.notifier.err = ErrNoAddress
	r.pass()
	r.later(24 * time.Hour)
	if len(r.notifier.notices) != 1 {
		t.Errorf("no address, no retries: %d attempts", len(r.notifier.notices))
	}
	if _, throttled := r.ledger.caps["u-p1"]; !throttled {
		t.Error("the throttle stands without the mail")
	}
}

func TestOnlyTheTiersWithAMonthlyCapAreCounted(t *testing.T) {
	r := newRig(map[string]float64{}, project("p1", "free"))
	r.pass()
	if len(r.usage.tiers) != 1 || len(r.usage.tiers[0]) != 2 || r.usage.tiers[0][0] != "free" || r.usage.tiers[0][1] != "standard" {
		t.Errorf("traffic on a plan with a cap counts, paid-plan traffic does not: %v", r.usage.tiers)
	}
	r.enforcer.limits.StandardCap = config.EgressCap{ThrottleBitsPerSecond: 1_000_000}
	r.clock = r.clock.Add(time.Hour)
	r.pass()
	if got := r.usage.tiers[1]; len(got) != 1 || got[0] != "free" {
		t.Errorf("a plan with no cap is left out: %v", got)
	}
}

type blockingNotifier struct {
	started, release chan struct{}
	calls            int32
}

func (b *blockingNotifier) OverCap(context.Context, Notice) error {
	atomic.AddInt32(&b.calls, 1)
	b.started <- struct{}{}
	<-b.release
	return nil
}

func TestASlowMailDoesNotHoldUpTheSweep(t *testing.T) {
	r := newRig(map[string]float64{"u-p1": 2500}, project("p1", "free"))
	slow := &blockingNotifier{started: make(chan struct{}, 4), release: make(chan struct{})}
	r.enforcer.deps.Notifier = slow
	r.enforcer.async = true
	done := make(chan struct{})
	go func() { r.pass(); close(done) }()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Sample waited for the mail")
	}
	<-slow.started
	r.later(10 * time.Minute) // the mail is still going: no second sender is started
	select {
	case <-slow.started:
		t.Error("a second mail run started while the first was still going")
	case <-time.After(300 * time.Millisecond): // a second run would signal at once; this only bounds the wait
	}
	if got := atomic.LoadInt32(&slow.calls); got != 1 {
		t.Errorf("one mail run at a time: %d", got)
	}
	close(slow.release)
	for deadline := time.Now().Add(2 * time.Second); !r.ledger.isNotified("u-p1") && time.Now().Before(deadline); {
		time.Sleep(5 * time.Millisecond)
	}
	if !r.ledger.isNotified("u-p1") {
		t.Error("the mail is recorded once it is sent")
	}
}
