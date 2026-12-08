//go:build integration

package postgres

import (
	"context"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/creditmeter"
	"github.com/excalibase/provisioning-poc/internal/credits"
)

const surgeGiB = int64(1) << 30

// surgeOrg is an org with a project and one app, on a store whose meter would bill the org.
func surgeOrg(t *testing.T, person string) (*Store, string, string, string) {
	t.Helper()
	store := testStore(t)
	org := creditPerson(t, store, person)
	project := "proj-" + person
	newDatabase(t, store, project, org)
	addContainerApp(t, store, project, "app-"+person)
	return store, org, project, "app-" + person
}

func surgeWindow(project, app, deploy string, from time.Time, length time.Duration) apphost.SurgeWindow {
	return apphost.SurgeWindow{ProjectID: project, AppID: app, DeployID: deploy, From: from, Until: from.Add(length), CPUMilli: 1000, MemoryBytes: surgeGiB}
}

func surgeHour(t *testing.T, store *Store) time.Time {
	t.Helper()
	return databaseNow(t, store).Truncate(time.Hour).Add(-3 * time.Hour)
}

func windowsOf(t *testing.T, store *Store, org string, from, to time.Time) []creditmeter.SurgeWindow {
	t.Helper()
	windows, err := store.SurgeWindows(context.Background(), org, from, to)
	if err != nil {
		t.Fatal(err)
	}
	return windows
}

func TestOpenSurge_RecordsTheWindowUnderTheOrgOfTheAppsProject(t *testing.T) {
	store, org, project, app := surgeOrg(t, "sg1")
	hour := surgeHour(t, store)
	if err := store.OpenSurge(context.Background(), surgeWindow(project, app, "d-1", hour.Add(10*time.Minute), 30*time.Minute)); err != nil {
		t.Fatal(err)
	}
	got := windowsOf(t, store, org, hour, hour.Add(time.Hour))
	if len(got) != 1 || !got[0].From.Equal(hour.Add(10*time.Minute)) || !got[0].To.Equal(hour.Add(40*time.Minute)) ||
		got[0].CPUMilli != 1000 || got[0].MemoryBytes != surgeGiB {
		t.Fatalf("windows = %+v", got)
	}
	if other := windowsOf(t, store, "org-nobody", hour, hour.Add(time.Hour)); len(other) != 0 {
		t.Fatalf("another org sees %+v", other)
	}
}

func TestOpenSurge_OfAnAppThatIsNotThereRecordsNothingAndSaysSo(t *testing.T) {
	store, _, project, _ := surgeOrg(t, "sg2")
	if err := store.OpenSurge(context.Background(), surgeWindow(project, "app-ghost", "d-1", surgeHour(t, store), time.Minute)); err == nil {
		t.Fatal("a window of an app nobody owns was recorded")
	}
}

// The same switch recorded twice (a retry, a second replica, a restart) is one window, never two and never longer.
func TestOpenSurge_RecordedAgainChangesNothing(t *testing.T) {
	store, org, project, app := surgeOrg(t, "sg3")
	hour := surgeHour(t, store)
	window := surgeWindow(project, app, "d-1", hour, 30*time.Minute)
	if err := store.OpenSurge(context.Background(), window); err != nil {
		t.Fatal(err)
	}
	later := window
	later.From, later.Until = hour.Add(20*time.Minute), hour.Add(2*time.Hour)
	if err := store.OpenSurge(context.Background(), later); err != nil {
		t.Fatal(err)
	}
	got := windowsOf(t, store, org, hour, hour.Add(3*time.Hour))
	if len(got) != 1 || !got[0].From.Equal(window.From) || !got[0].To.Equal(window.Until) {
		t.Fatalf("windows = %+v, want the first record alone", got)
	}
}

func TestOpenSurge_TheNextWindowOfTheAppEndsTheOneStillOpenWhereItStarts(t *testing.T) {
	store, org, project, app := surgeOrg(t, "sg4")
	hour := surgeHour(t, store)
	if err := store.OpenSurge(context.Background(), surgeWindow(project, app, "d-1", hour, time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := store.OpenSurge(context.Background(), surgeWindow(project, app, "d-2", hour.Add(20*time.Minute), 30*time.Minute)); err != nil {
		t.Fatal(err)
	}
	got := windowsOf(t, store, org, hour, hour.Add(2*time.Hour))
	if len(got) != 2 || !got[0].To.Equal(hour.Add(20*time.Minute)) || !got[1].From.Equal(hour.Add(20*time.Minute)) {
		t.Fatalf("windows = %+v: two sets are never warm at once, so the first ends at 20 minutes", got)
	}
}

func TestCloseAppSurge_EndsTheOpenWindowNowButNeverLaterThanItsOwnEnd(t *testing.T) {
	store, org, project, app := surgeOrg(t, "sg5")
	hour := surgeHour(t, store)
	ctx := context.Background()
	if err := store.OpenSurge(ctx, surgeWindow(project, app, "d-1", hour, time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := store.CloseAppSurge(ctx, project, app, hour.Add(25*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := store.CloseAppSurge(ctx, project, app, hour.Add(50*time.Minute)); err != nil {
		t.Fatal(err)
	}
	got := windowsOf(t, store, org, hour, hour.Add(2*time.Hour))
	if len(got) != 1 || !got[0].To.Equal(hour.Add(25*time.Minute)) {
		t.Fatalf("windows = %+v: a second close must not move the end", got)
	}
	// A close after the window's own end changes nothing: the copies had stopped by then.
	if err := store.OpenSurge(ctx, surgeWindow(project, app, "d-2", hour.Add(time.Hour), 10*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := store.CloseAppSurge(ctx, project, app, hour.Add(3*time.Hour)); err != nil {
		t.Fatal(err)
	}
	later := windowsOf(t, store, org, hour.Add(time.Hour), hour.Add(4*time.Hour))
	if len(later) != 1 || !later[0].To.Equal(hour.Add(70*time.Minute)) {
		t.Fatalf("windows = %+v: the end is the window's own", later)
	}
}

func TestSurgeWindows_ReturnsOnlyTheOnesThatOverlapTheHourWithTheirEffectiveEnd(t *testing.T) {
	store, org, project, app := surgeOrg(t, "sg6")
	hour := surgeHour(t, store)
	ctx := context.Background()
	for _, window := range []apphost.SurgeWindow{
		surgeWindow(project, app, "before", hour.Add(-time.Hour), 30*time.Minute),
		surgeWindow(project, app, "straddles", hour.Add(-10*time.Minute), 20*time.Minute),
		surgeWindow(project, app, "inside", hour.Add(15*time.Minute), 10*time.Minute),
	} {
		if err := store.OpenSurge(ctx, window); err != nil {
			t.Fatal(err)
		}
	}
	got := windowsOf(t, store, org, hour, hour.Add(time.Hour))
	// "before" ended an hour earlier; "straddles" was closed by "inside" opening at 15 minutes.
	if len(got) != 2 {
		t.Fatalf("windows = %+v, want the one that straddles the start and the one inside", got)
	}
}

func TestSurgeWindows_OutliveTheirApp(t *testing.T) {
	store, org, project, app := surgeOrg(t, "sg7")
	hour := surgeHour(t, store)
	if err := store.OpenSurge(context.Background(), surgeWindow(project, app, "d-1", hour, 30*time.Minute)); err != nil {
		t.Fatal(err)
	}
	mustExec(t, store, `DELETE FROM apps WHERE project_id = $1 AND id = $2`, project, app)
	if got := windowsOf(t, store, org, hour, hour.Add(time.Hour)); len(got) != 1 {
		t.Fatalf("the app was deleted and its warm time with it: %+v", got)
	}
}

func TestSurgeWindows_ArenNotBilledForAPlanTheMeterDoesNotCharge(t *testing.T) {
	store, org, project, app := surgeOrg(t, "sg8")
	hour := surgeHour(t, store)
	if err := store.OpenSurge(context.Background(), surgeWindow(project, app, "d-1", hour, 30*time.Minute)); err != nil {
		t.Fatal(err)
	}
	store.SetCreditAllowance(func(string) (creditmeter.Allowance, bool) { return creditmeter.Allowance{}, false })
	if got := windowsOf(t, store, org, hour, hour.Add(time.Hour)); len(got) != 0 {
		t.Fatalf("an unmetered plan has windows: %+v", got)
	}
}

// The meter, the real ledger and the window store together: one hour, billed once, however many meters run.
func TestTheMeterBillsASurgeHourOnceThroughTheRealLedgerHoweverManyMetersRun(t *testing.T) {
	store, org, project, app := surgeOrg(t, "sg9")
	hour := surgeHour(t, store)
	fundAt(t, store, org, "seed-sg9", credits.FromDollars(5), nil, hour.Add(-time.Hour))
	putSample(t, store, org, hour, 0) // the org is sampled, so the meter reaches the hour
	if err := store.OpenSurge(context.Background(), surgeWindow(project, app, "d-1", hour.Add(10*time.Minute), 30*time.Minute)); err != nil {
		t.Fatal(err)
	}
	prices := creditmeter.Prices{Version: "v1", VCPUMonth: credits.FromDollars(12), RAMGiBMonth: credits.FromDollars(6), DiskGiBMonth: 120_000}
	newMeter := func() *creditmeter.Meter {
		return creditmeter.NewMeter(store, credits.NewService(store, trialRules(40), nil), prices).WithSurgeBilling(store, 100)
	}
	results := race([]func() error{
		func() error { return newMeter().Run(context.Background()) },
		func() error { return newMeter().Run(context.Background()) },
		func() error { return newMeter().Run(context.Background()) },
	})
	for _, err := range results {
		if err != nil {
			t.Fatal(err)
		}
	}
	var entries int
	var amount int64
	if err := store.db.QueryRow(`SELECT count(*), COALESCE(sum(amount_micros), 0) FROM credit_entries WHERE org_id = $1 AND kind = 'usage' AND period_start = $2`, org, hour).Scan(&entries, &amount); err != nil {
		t.Fatal(err)
	}
	if entries != 1 || amount != -12329 {
		t.Fatalf("one vCPU and 1 GiB warm for half an hour: %d entries, %d micros, want one of -12329", entries, amount)
	}
	creditInvariant(t, store, org)
}

// A window is at most a day long (the hard cap on a standby), which is what lets the meter read only the last day of starts.
func TestOpenSurge_AWindowLongerThanADayIsRefusedAndADayIsRead(t *testing.T) {
	store, org, project, app := surgeOrg(t, "sg10")
	hour := surgeHour(t, store)
	ctx := context.Background()
	if err := store.OpenSurge(ctx, surgeWindow(project, app, "too-long", hour.Add(-26*time.Hour), 24*time.Hour+time.Minute)); err == nil {
		t.Fatal("a window longer than a day was recorded")
	}
	if err := store.OpenSurge(ctx, surgeWindow(project, app, "a-day", hour.Add(-23*time.Hour), 24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	got := windowsOf(t, store, org, hour, hour.Add(time.Hour))
	if len(got) != 1 || !got[0].To.Equal(hour.Add(time.Hour)) {
		t.Fatalf("windows = %+v: the day-long window covers the hour", got)
	}
}

// A canary's own windows (EXC-919) and the warm set of its promote share a deploy: each is kept, and one ends where the next starts.
func TestOpenSurge_ACanarysWindowsAndItsPromotesWarmSetFollowOneAnother(t *testing.T) {
	store, org, project, app := surgeOrg(t, "sgcanary")
	hour := surgeHour(t, store)
	for i, key := range []string{"d-1/canary/1", "d-1/canary/2", "d-1"} {
		if err := store.OpenSurge(context.Background(), surgeWindow(project, app, key, hour.Add(time.Duration(i*10)*time.Minute), 30*time.Minute)); err != nil {
			t.Fatal(err)
		}
	}
	got := windowsOf(t, store, org, hour, hour.Add(time.Hour))
	if len(got) != 3 {
		t.Fatalf("windows = %+v, want three", got)
	}
	for i, minutes := range []time.Duration{10, 10, 30} {
		if length := got[i].To.Sub(got[i].From); length != minutes*time.Minute {
			t.Errorf("window %d runs %v, want %v", i, length, minutes*time.Minute)
		}
	}
}
