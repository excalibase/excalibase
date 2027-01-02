package main

import (
	"bytes"
	"context"
	"errors"
	"log"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/accountdelete"
	"github.com/excalibase/provisioning-poc/internal/service"
	pgstore "github.com/excalibase/provisioning-poc/internal/storage/postgres"
)

type fakeRetentionWork struct {
	reports []pgstore.EmailRetentionReport
	cutoffs []time.Time
	err     error
	links   int64
}

func (f *fakeRetentionWork) SweepDeletedAccountEmails(_ context.Context, cutoff time.Time, _ int) (pgstore.EmailRetentionReport, error) {
	f.cutoffs = append(f.cutoffs, cutoff)
	if f.err != nil {
		return pgstore.EmailRetentionReport{}, f.err
	}
	if len(f.reports) == 0 {
		return pgstore.EmailRetentionReport{}, nil
	}
	report := f.reports[0]
	f.reports = f.reports[1:]
	return report, nil
}

func (f *fakeRetentionWork) PurgeStaleEmailVerifications(context.Context, time.Time, int) (int64, error) {
	return f.links, nil
}

func (f *fakeRetentionWork) FirstDeletedAccountDue(context.Context, time.Time) (time.Time, bool, error) {
	return time.Time{}, false, f.err
}

type countNotifier struct{ raised, resolved int }

func (n *countNotifier) Notify(_ context.Context, change service.AlertChange) {
	if change.Raised != nil {
		n.raised++
	}
	if change.Resolved != nil {
		n.resolved++
	}
}

func captureRetentionLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	return &buf
}

var retentionClock = time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)

func newPass(work *fakeRetentionWork, keyed bool) (emailRetentionPass, *countNotifier, *service.AlertingService) {
	alerts := service.NewAlertingService("")
	notifier := &countNotifier{}
	return emailRetentionPass{work: work, keyed: keyed, alerts: emailRetentionAlerts{alerts: alerts, notifier: notifier}, now: func() time.Time { return retentionClock }, refuse: mayRemoveNow}, notifier, alerts
}

func TestWithoutAKeyTheSweepDoesNothingButSaysSoEveryTickAndAlertsOnce(t *testing.T) {
	buf := captureRetentionLog(t)
	work := &fakeRetentionWork{}
	pass, notifier, alerts := newPass(work, false)
	pass.run(context.Background())
	pass.run(context.Background())
	if len(work.cutoffs) != 0 {
		t.Fatalf("the sweep ran without a key: %v", work.cutoffs)
	}
	if got := strings.Count(buf.String(), "ACCOUNT_EMAIL_HASH_KEY"); got != 2 {
		t.Fatalf("%d log lines for 2 ticks:\n%s", got, buf.String())
	}
	if notifier.raised != 1 || len(alerts.GetActiveAlerts()) != 1 {
		t.Fatalf("raised %d, open %d, want one alert raised once", notifier.raised, len(alerts.GetActiveAlerts()))
	}
}

func TestTheAlertResolvesOnceTheKeyIsSet(t *testing.T) {
	captureRetentionLog(t)
	work := &fakeRetentionWork{}
	pass, notifier, alerts := newPass(work, false)
	pass.run(context.Background())
	pass.keyed = true
	pass.run(context.Background())
	if notifier.resolved != 1 || len(alerts.GetActiveAlerts()) != 0 {
		t.Fatalf("resolved %d, open %d", notifier.resolved, len(alerts.GetActiveAlerts()))
	}
}

func TestTheSweepCutsOffAtTheHashDayAndWorksBatchesUntilOneIsShort(t *testing.T) {
	buf := captureRetentionLog(t)
	work := &fakeRetentionWork{links: 3, reports: []pgstore.EmailRetentionReport{{Accounts: emailRetentionBatch}, {Accounts: 5, Waiting: 1}}}
	pass, _, _ := newPass(work, true)
	pass.run(context.Background())
	if len(work.cutoffs) != 2 {
		t.Fatalf("%d batches, want 2", len(work.cutoffs))
	}
	if want := retentionClock.AddDate(0, 0, -9); !work.cutoffs[0].Equal(want) {
		t.Fatalf("cutoff %v, want %v", work.cutoffs[0], want)
	}
	if !strings.Contains(buf.String(), "accounts=205 waiting=1 staleMailedLinks=3") {
		t.Fatalf("log: %s", buf.String())
	}
}

// A platform backup taken before the address is hashed still holds it. Backups are kept 10 days
// (platformDb.backup.retention of the platform-aio chart, which is not in this repository), and the newest one
// from before that window stays until the next daily backup is inside it.
func TestTheHashedAddressLeavesTheBackupsInsideTheDeadline(t *testing.T) {
	const day = 24 * time.Hour
	const backupRetention, backupInterval = 10 * day, day
	if got := accountdelete.HashAddressAfter + backupRetention + backupInterval; got > accountdelete.PersonalDataDeadline {
		t.Fatalf("the address is in backups until %v after the request, past %v", got, accountdelete.PersonalDataDeadline)
	}
}

// The address is still there for the whole cancel window and for the notice that a deletion is stuck.
func TestTheAddressIsHashedAfterTheCancelWindowAndTheStuckNotice(t *testing.T) {
	if accountdelete.HashAddressAfter <= accountdelete.GracePeriod+accountdelete.StuckAfter {
		t.Fatalf("hashed %v after the request, before a deletion can be told it is stuck (%v)",
			accountdelete.HashAddressAfter, accountdelete.GracePeriod+accountdelete.StuckAfter)
	}
}

func TestAFailedSweepIsLoggedAndNeverSkipsTheRest(t *testing.T) {
	buf := captureRetentionLog(t)
	work := &fakeRetentionWork{err: errors.New("account u1: database error 23505"), links: 1}
	pass, _, _ := newPass(work, true)
	pass.run(context.Background())
	if !strings.Contains(buf.String(), "database error 23505") || !strings.Contains(buf.String(), "staleMailedLinks=1") {
		t.Fatalf("log: %s", buf.String())
	}
}

// accountsAsked are deleted accounts by the day their deletion was asked, the oldest first.
type accountsAsked struct {
	fakeRetentionWork
	mu    sync.Mutex // a pass in the background and the test use it at once
	asked []time.Time
	links int
}

// seen answers how many addresses are left and how often the old links were looked at.
func (a *accountsAsked) seen() (left, links int) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return len(a.asked), a.links
}

func (a *accountsAsked) FirstDeletedAccountDue(_ context.Context, cutoff time.Time) (time.Time, bool, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.asked) == 0 || a.asked[0].After(cutoff) {
		return time.Time{}, false, nil
	}
	return a.asked[0], true, nil
}

func (a *accountsAsked) SweepDeletedAccountEmails(_ context.Context, cutoff time.Time, limit int) (report pgstore.EmailRetentionReport, err error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for len(a.asked) > 0 && !a.asked[0].After(cutoff) && report.Accounts < limit {
		a.asked = a.asked[1:]
		report.Accounts++
	}
	return report, nil
}

func (a *accountsAsked) PurgeStaleEmailVerifications(context.Context, time.Time, int) (int64, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.links++
	return 0, nil
}

// While nothing may be removed, no address is changed. Staff are told once, as soon as an address is due, and by when it has to
// be done. The first pass that may go on does every address that waited, and no day is counted anew.
func TestAddressesWaitForTheStaffsYesAndAreThenAllDone(t *testing.T) {
	captureRetentionLog(t)
	due := retentionClock.Add(3 * time.Hour)
	work := &accountsAsked{}
	for i := range emailRetentionBatch + 20 { // the last five are not due yet when the staff say yes
		at := due
		if i >= emailRetentionBatch+15 {
			at = due.AddDate(0, 0, 1)
		}
		work.asked = append(work.asked, at.Add(-accountdelete.HashAddressAfter))
	}
	pass, notifier, alerts := newPass(&fakeRetentionWork{}, true)
	refused, hour := errors.New("staff have to look first"), 0
	pass.work, pass.now = work, func() time.Time { return retentionClock.Add(time.Duration(hour) * time.Hour) }
	pass.refuse = func(context.Context) error { return refused }
	for ; hour < 20; hour++ {
		pass.run(t.Context())
		if told := min(1, hour/3); notifier.raised != told || len(alerts.GetActiveAlerts()) != told {
			t.Fatalf("hour %d: told %d times, %d open, want %d", hour, notifier.raised, len(alerts.GetActiveAlerts()), told)
		}
	}
	if open := alerts.GetActiveAlerts(); !strings.Contains(open[0].Message, "by "+due.Format(time.RFC3339)) {
		t.Errorf("staff read no time by which it has to be done: %s", open[0].Message)
	}
	if left, links := work.seen(); left != emailRetentionBatch+20 || links != hour {
		t.Errorf("%d addresses left, the old links were looked at %d times in %d hours", left, links, hour)
	}
	refused = nil
	pass.run(t.Context())
	if left, _ := work.seen(); left != 5 || notifier.resolved != 1 || len(alerts.GetActiveAlerts()) != 0 {
		t.Errorf("after the yes %d addresses are left, want the 5 that are not due; over was told %d times", left, notifier.resolved)
	}
}
