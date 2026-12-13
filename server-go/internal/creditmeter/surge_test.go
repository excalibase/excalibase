package creditmeter

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/credits"
)

// fakeSurge answers the windows an org held warm, as the store's overlap with the hour would.
type fakeSurge struct {
	windows []SurgeWindow
	err     error
	asked   int
}

func (f *fakeSurge) SurgeWindows(_ context.Context, _ string, from, to time.Time) ([]SurgeWindow, error) {
	f.asked++
	if f.err != nil {
		return nil, f.err
	}
	var found []SurgeWindow
	for _, window := range f.windows {
		if window.From.Before(to) && window.To.After(from) {
			found = append(found, window)
		}
	}
	return found, nil
}

func idle(string, time.Time, time.Time) ([]Slot, error) { return nil, nil }

func TestSurgeCost_IsTheWarmSetsVCPUAndRAMForTheTimeItWasWarmOnly(t *testing.T) {
	from := day.Add(12 * time.Hour)
	// One vCPU and 1 GiB warm for half an hour: (7.30 + 2.90) container rates / 730 / 2 dollars.
	window := SurgeWindow{From: from.Add(10 * time.Minute), To: from.Add(40 * time.Minute), CPUMilli: 1000, MemoryBytes: gib}
	if got := SurgeCost([]SurgeWindow{window}, from, from.Add(time.Hour), planPrices, 100); got != 6986 {
		t.Fatalf("cost = %d micros, want 6986", got)
	}
}

func TestSurgeCost_CountsOnlyTheOverlapWithTheHour(t *testing.T) {
	from := day.Add(12 * time.Hour)
	// Warm from 11:30 to 12:30: only the half hour inside the hour is this hour's.
	window := SurgeWindow{From: from.Add(-30 * time.Minute), To: from.Add(30 * time.Minute), CPUMilli: 1000, MemoryBytes: gib}
	inside := SurgeCost([]SurgeWindow{window}, from, from.Add(time.Hour), planPrices, 100)
	before := SurgeCost([]SurgeWindow{window}, from.Add(-time.Hour), from, planPrices, 100)
	if inside != 6986 || before != 6986 {
		t.Fatalf("each hour holds half the window: inside %d, before %d, want 6986 each", inside, before)
	}
	if got := SurgeCost([]SurgeWindow{window}, from.Add(time.Hour), from.Add(2*time.Hour), planPrices, 100); got != 0 {
		t.Fatalf("an hour after the window costs %d", got)
	}
}

func TestSurgeCost_FollowsThePercentOfTheAppPrices(t *testing.T) {
	from := day.Add(12 * time.Hour)
	window := SurgeWindow{From: from, To: from.Add(time.Hour), CPUMilli: 1000, MemoryBytes: gib}
	full := SurgeCost([]SurgeWindow{window}, from, from.Add(time.Hour), planPrices, 100)
	half := SurgeCost([]SurgeWindow{window}, from, from.Add(time.Hour), planPrices, 50)
	none := SurgeCost([]SurgeWindow{window}, from, from.Add(time.Hour), planPrices, 0)
	if full != 13973 || half != 6986 || none != 0 {
		t.Fatalf("full %d half %d none %d, want 13973, 6986, 0", full, half, none)
	}
}

func TestSurgeCost_TwoWindowsAreRoundedOnceForTheHour(t *testing.T) {
	from := day.Add(12 * time.Hour)
	one := SurgeWindow{From: from, To: from.Add(time.Minute), CPUMilli: 1000}
	two := SurgeWindow{From: from.Add(time.Minute), To: from.Add(2 * time.Minute), CPUMilli: 1000}
	each := SurgeCost([]SurgeWindow{one}, from, from.Add(time.Hour), planPrices, 100)
	both := SurgeCost([]SurgeWindow{one, two}, from, from.Add(time.Hour), planPrices, 100)
	if each != 167 || both != 333 {
		t.Fatalf("each %d both %d, want 167 and 333 (not 334)", each, both)
	}
}

func surgeMeter(store *fakeStore, ledger *fakeLedger, surge *fakeSurge) *Meter {
	return newMeter(store, ledger).WithSurgeBilling(surge, 100)
}

func TestMeter_BillsASurgeWindowInTheHourItFellInEvenWithNothingElseRunning(t *testing.T) {
	from := day.Add(12 * time.Hour)
	surge := &fakeSurge{windows: []SurgeWindow{{From: from.Add(10 * time.Minute), To: from.Add(40 * time.Minute), CPUMilli: 1000, MemoryBytes: gib}}}
	ledger := newLedger(credits.FromDollars(10))
	store := &fakeStore{now: day.Add(13*time.Hour + 30*time.Minute), orgs: []MeterOrg{org(from)}, slots: idle}
	if err := surgeMeter(store, ledger, surge).Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(ledger.order) != 1 || ledger.order[0].Amount != 6986 {
		t.Fatalf("debits = %+v, want one of 6986", ledger.order)
	}
	details := ledger.order[0].Details
	if details["surgeMicros"] != credits.Micros(6986) || details["surgeWindows"] != 1 {
		t.Fatalf("the debit does not say what the surge cost: %+v", details)
	}
}

func TestMeter_AddsTheSurgeToWhatTheSamplesCost(t *testing.T) {
	from := day.Add(12 * time.Hour)
	surge := &fakeSurge{windows: []SurgeWindow{{From: from, To: from.Add(time.Hour), CPUMilli: 1000, MemoryBytes: gib}}}
	ledger := newLedger(credits.FromDollars(10))
	store := &fakeStore{now: day.Add(13*time.Hour + 30*time.Minute), orgs: []MeterOrg{org(from)}, slots: busy}
	if err := surgeMeter(store, ledger, surge).Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if want := quarterHour + 13973; ledger.order[0].Amount != want {
		t.Fatalf("amount = %d, want %d", ledger.order[0].Amount, want)
	}
}

func TestMeter_WithoutSurgeBillingNeverAsksForWindows(t *testing.T) {
	surge := &fakeSurge{windows: []SurgeWindow{{From: day.Add(12 * time.Hour), To: day.Add(13 * time.Hour), CPUMilli: 1000}}}
	ledger := newLedger(credits.FromDollars(10))
	store := &fakeStore{now: day.Add(13*time.Hour + 30*time.Minute), orgs: []MeterOrg{org(day.Add(12 * time.Hour))}, slots: idle}
	if err := newMeter(store, ledger).Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if surge.asked != 0 || len(ledger.order) != 0 {
		t.Fatalf("asked %d times, %d debits with surge billing off", surge.asked, len(ledger.order))
	}
}

// A crash between the debit and the watermark, then a second pass or a second replica, bills the hour once.
func TestMeter_ARepeatedPassBillsTheSurgeHourOnce(t *testing.T) {
	from := day.Add(12 * time.Hour)
	surge := &fakeSurge{windows: []SurgeWindow{{From: from, To: from.Add(30 * time.Minute), CPUMilli: 1000, MemoryBytes: gib}}}
	ledger := newLedger(credits.FromDollars(10))
	store := &fakeStore{now: day.Add(13*time.Hour + 30*time.Minute), orgs: []MeterOrg{org(from)}, slots: idle}
	meter := surgeMeter(store, ledger, surge)
	if err := meter.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	ledger.marks["org-1"] = from // the watermark write was lost
	if err := surgeMeter(store, ledger, surge).Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(ledger.order) != 1 || ledger.covered != credits.FromDollars(10)-6986 {
		t.Fatalf("the hour was billed %d times, the credit left is %d", len(ledger.order), ledger.covered)
	}
}

func TestMeter_AHourWhoseSurgeCannotBeReadIsNotBilledOrSkipped(t *testing.T) {
	from := day.Add(12 * time.Hour)
	surge := &fakeSurge{err: errors.New("database down")}
	ledger := newLedger(credits.FromDollars(10))
	store := &fakeStore{now: day.Add(13*time.Hour + 30*time.Minute), orgs: []MeterOrg{org(from)}, slots: busy}
	if err := surgeMeter(store, ledger, surge).Run(context.Background()); err == nil {
		t.Fatal("a surge that could not be read was billed as none")
	}
	if len(ledger.order) != 0 || !ledger.marks["org-1"].IsZero() {
		t.Fatalf("the hour was billed or passed: %d debits, watermark %v", len(ledger.order), ledger.marks["org-1"])
	}
}
