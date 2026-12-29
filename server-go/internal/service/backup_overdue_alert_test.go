package service

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
)

type standings struct {
	of     map[string]BackupStanding
	failOf map[string]error
	hang   bool
}

func (s *standings) Standing(ctx context.Context, inst *domain.DatabaseInstance) (BackupStanding, error) {
	if s.hang {
		<-ctx.Done()
		return BackupStandingUnknown, ctx.Err()
	}
	return s.of[inst.ProjectID], s.failOf[inst.ProjectID]
}

func overdueMonitor(t *testing.T, ids ...string) (*BackupOverdueMonitor, *standings, *fakestore.Instances, *recordingNotifier, *AlertingService, *poolClock) {
	t.Helper()
	store := fakestore.NewInstances()
	for _, id := range ids {
		store.Items[id] = standingProject(id)
	}
	source := &standings{of: map[string]BackupStanding{}, failOf: map[string]error{}}
	alerts := NewAlertingService(t.TempDir())
	clock := &poolClock{at: standingNow}
	monitor := NewBackupOverdueMonitor(store, source, alerts, clock.now)
	notifier := &recordingNotifier{}
	monitor.SetNotifier(notifier)
	return monitor, source, store, notifier, alerts, clock
}

func TestBackupOverdueRaisesOneAlertAndEndsItWhenABackupFinishes(t *testing.T) {
	monitor, source, _, notifier, alerts, clock := overdueMonitor(t, "bad", "fine")
	source.of["bad"], source.of["fine"] = BackupOverdue, BackupCurrent
	for range 100 {
		monitor.Sample(context.Background())
		clock.at = clock.at.Add(time.Minute)
	}
	open := alerts.GetActiveAlerts()
	if len(open) != 1 || open[0].Metric != "backup.overdue:bad" || open[0].ProjectID != "" || notifier.raised != 1 {
		t.Fatalf("open %+v, raised %d; want one platform alert for bad", open, notifier.raised)
	}
	source.of["bad"] = BackupStandingUnknown // a backup runs, or the database sleeps
	monitor.Sample(context.Background())
	if len(alerts.GetActiveAlerts()) != 1 || notifier.resolved != 0 {
		t.Fatal("an unknown standing must leave the alert as it is")
	}
	source.of["bad"] = BackupCurrent
	monitor.Sample(context.Background())
	if len(alerts.GetActiveAlerts()) != 0 || notifier.resolved != 1 {
		t.Fatalf("still open %+v", alerts.GetActiveAlerts())
	}
}

func TestBackupOverdueAlertEndsWhenNothingIsOwedAnyMore(t *testing.T) {
	for name, stop := range map[string]func(*fakestore.Instances){
		"paused":                        func(s *fakestore.Instances) { s.Items["p1"].Status = "PAUSED" },
		"deletion is pending":           func(s *fakestore.Instances) { s.Items["p1"].Status = "PENDING_DELETION" },
		"backups off":                   func(s *fakestore.Instances) { s.Items["p1"].BackupEnabled = nil },
		"being deleted":                 func(s *fakestore.Instances) { s.Items["p1"].Status = "DELETING" },
		"its backups wait for deletion": func(s *fakestore.Instances) { s.Items["p1"].Status = "BACKUPS_PENDING_DELETE" },
		"the project is gone":           func(s *fakestore.Instances) { delete(s.Items, "p1") },
	} {
		t.Run(name, func(t *testing.T) {
			monitor, source, store, _, alerts, _ := overdueMonitor(t, "p1")
			source.of["p1"] = BackupOverdue
			monitor.Sample(context.Background())
			stop(store)
			source.of["p1"] = BackupStandingUnknown
			monitor.Sample(context.Background())
			if open := alerts.GetActiveAlerts(); len(open) != 0 {
				t.Fatalf("still open %+v", open)
			}
		})
	}
}

func TestBackupOverdueAlertEndsWhenTheScheduleIsSwitchedOff(t *testing.T) {
	monitor, source, _, notifier, alerts, _ := overdueMonitor(t, "p1")
	source.of["p1"] = BackupOverdue
	monitor.Sample(context.Background())
	source.of["p1"] = BackupNotOwed
	monitor.Sample(context.Background())
	if open := alerts.GetActiveAlerts(); len(open) != 0 || notifier.resolved != 1 {
		t.Fatalf("still open %+v", open)
	}
}

func TestBackupOverdueSaysCannotBeReadAfterADayOfFailedReads(t *testing.T) {
	monitor, source, _, notifier, alerts, clock := overdueMonitor(t, "p1")
	source.failOf["p1"] = errors.New("store unreachable")
	monitor.Sample(context.Background())
	clock.at = clock.at.Add(23 * time.Hour)
	monitor.Sample(context.Background())
	if notifier.raised != 0 {
		t.Fatal("raised before a day had passed")
	}
	clock.at = clock.at.Add(2 * time.Hour)
	monitor.Sample(context.Background())
	monitor.Sample(context.Background())
	open := alerts.GetActiveAlerts()
	if len(open) != 1 || notifier.raised != 1 || !strings.Contains(open[0].Message, "cannot be read") || strings.Contains(open[0].Message, "no finished backup") {
		t.Fatalf("open %+v", open)
	}
}

func TestBackupOverdueForgetsAFailedReadOnceTheListIsReadAgain(t *testing.T) {
	monitor, source, _, notifier, _, clock := overdueMonitor(t, "p1")
	source.failOf["p1"] = errors.New("down")
	monitor.Sample(context.Background())
	delete(source.failOf, "p1")
	monitor.Sample(context.Background())
	source.failOf["p1"] = errors.New("down")
	clock.at = clock.at.Add(25 * time.Hour)
	monitor.Sample(context.Background())
	if notifier.raised != 0 {
		t.Fatal("two separate failures a day apart were counted as one day of failures")
	}
}

func TestBackupOverdueGivesUpOnAListThatHangs(t *testing.T) {
	monitor, source, _, notifier, _, _ := overdueMonitor(t, "p1")
	source.hang = true
	monitor.readLimit = 10 * time.Millisecond
	done := make(chan struct{})
	go func() { monitor.Sample(context.Background()); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the pass hung")
	}
	if notifier.raised != 0 {
		t.Fatal("a list that hangs is not a missing backup")
	}
}

type brokenInstances struct{ *fakestore.Instances }

func (brokenInstances) FindAll() ([]*domain.DatabaseInstance, error) { return nil, errors.New("down") }

type brokenAlertTable struct{ AlertStore }

func (brokenAlertTable) GetActiveAlerts(context.Context) ([]domain.Alert, error) {
	return nil, errors.New("down")
}

func TestBackupOverdueChangesNothingWhenTheProjectsOrTheAlertsCannotBeRead(t *testing.T) {
	monitor, source, store, notifier, alerts, _ := overdueMonitor(t, "p1")
	source.of["p1"] = BackupOverdue
	monitor.Sample(context.Background())
	monitor.instances = brokenInstances{store}
	monitor.Sample(context.Background())
	if len(alerts.GetActiveAlerts()) != 1 || notifier.resolved != 0 {
		t.Fatal("an unreadable project list ended the alert")
	}
	monitor.instances = store
	alerts.SetStore(brokenAlertTable{})
	monitor.Sample(context.Background())
	if notifier.raised != 1 {
		t.Fatalf("raised %d: an unreadable alert table must not raise it again", notifier.raised)
	}
}

type leaderAnswer struct {
	leads bool
	err   error
}

func (l leaderAnswer) IsLeader(context.Context) (bool, error) { return l.leads, l.err }

func TestBackupOverdueLoopRunsOnTheLeaderOnly(t *testing.T) {
	for name, leader := range map[string]leaderAnswer{"leader": {leads: true}, "follower": {}, "lock unreadable": {leads: true, err: errors.New("down")}} {
		t.Run(name, func(t *testing.T) {
			monitor, source, _, _, alerts, _ := overdueMonitor(t, "p1")
			source.of["p1"] = BackupOverdue
			stop := monitor.StartLoop(context.Background(), leader, time.Millisecond)
			defer stop()
			want := 0
			if name == "leader" {
				want = 1
			}
			deadline := time.Now().Add(200 * time.Millisecond)
			for time.Now().Before(deadline) && (want == 0 || len(alerts.GetActiveAlerts()) == 0) {
				time.Sleep(2 * time.Millisecond)
			}
			stop()
			if got := len(alerts.GetActiveAlerts()); got != want {
				t.Fatalf("open = %d, want %d", got, want)
			}
		})
	}
}

// alertTable is an alerts table in memory whose writes can fail, as a full disk makes them.
type alertTable struct {
	rows []domain.Alert
	full bool
}

func (a *alertTable) SaveAlert(_ context.Context, alert *domain.Alert) error {
	if a.full {
		return errors.New("no space left on device")
	}
	for i := range a.rows {
		if a.rows[i].ID == alert.ID {
			a.rows[i] = *alert
			return nil
		}
	}
	a.rows = append(a.rows, *alert)
	return nil
}

func (a *alertTable) GetActiveAlerts(context.Context) ([]domain.Alert, error) {
	var open []domain.Alert
	for _, row := range a.rows {
		if !row.Resolved {
			open = append(open, row)
		}
	}
	return open, nil
}

func (a *alertTable) GetActiveAlertsForProject(ctx context.Context, _ string) ([]domain.Alert, error) {
	return a.GetActiveAlerts(ctx)
}

func (a *alertTable) GetAlertHistory(context.Context, int) ([]domain.Alert, error) {
	return a.rows, nil
}

func TestBackupOverdueIsNotRaisedAgainAfterARestartOfThePlatform(t *testing.T) {
	first, source, store, _, alerts, clock := overdueMonitor(t, "p1")
	table := &alertTable{}
	alerts.SetStore(table)
	source.of["p1"] = BackupOverdue
	first.Sample(context.Background())
	restarted := NewBackupOverdueMonitor(store, source, alerts, clock.now)
	notifier := &recordingNotifier{}
	restarted.SetNotifier(notifier)
	restarted.Sample(context.Background())
	if len(table.rows) != 1 || notifier.raised != 0 {
		t.Fatalf("rows %d, raised again %d", len(table.rows), notifier.raised)
	}
}

func TestBackupOverdueAlertThatCouldNotBeSavedIsRaisedOnceItCan(t *testing.T) {
	monitor, source, _, _, alerts, _ := overdueMonitor(t, "p1")
	table := &alertTable{full: true}
	alerts.SetStore(table)
	source.of["p1"] = BackupOverdue
	monitor.Sample(context.Background())
	table.full = false
	monitor.Sample(context.Background())
	monitor.Sample(context.Background())
	if open, _ := table.GetActiveAlerts(context.Background()); len(open) != 1 {
		t.Fatalf("open %+v, want one", open)
	}
}
