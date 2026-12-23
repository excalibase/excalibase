package main

import (
	"bytes"
	"context"
	"errors"
	"log"
	"os"
	"strings"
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
	return emailRetentionPass{work: work, keyed: keyed, alerts: emailRetentionAlerts{alerts: alerts, notifier: notifier}, now: func() time.Time { return retentionClock }}, notifier, alerts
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
