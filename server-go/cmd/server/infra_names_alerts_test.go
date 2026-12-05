package main

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/email"
	"github.com/excalibase/provisioning-poc/internal/service"
)

type changeRecorder struct{ raised, resolved, severities []string }

func (c *changeRecorder) Notify(_ context.Context, change service.AlertChange) {
	if change.Raised != nil {
		c.raised = append(c.raised, change.Raised.Metric)
		c.severities = append(c.severities, change.Raised.Severity)
	}
	if change.Resolved != nil {
		c.resolved = append(c.resolved, change.Resolved.Metric)
	}
}

func openInfraNameAlerts(alerts *service.AlertingService, projectID string) int {
	open, err := alerts.OpenPlatformMetrics(context.Background())
	if err != nil || !open[infraNamesMissingMetric+projectID] {
		return 0
	}
	return 1
}

type mailSpy struct{ sent []email.Message }

func (m *mailSpy) Send(_ context.Context, msg email.Message) (string, error) {
	m.sent = append(m.sent, msg)
	return "id", nil
}

type oneAdmin struct{}

func (oneAdmin) PlatformAdminEmails(context.Context) ([]string, error) {
	return []string{"admin@example.test"}, nil
}

func TestMissingNamesRaiseOneCriticalAlertAndNotifyOnce(t *testing.T) {
	alerts := service.NewAlertingService(t.TempDir())
	notified := &changeRecorder{}
	watch := newInfraNamesAlerts(alerts, notified)

	watch.Missing("proj-a")
	watch.Missing("proj-a")

	if got := openInfraNameAlerts(alerts, "proj-a"); got != 1 {
		t.Fatalf("%d open alerts, want 1", got)
	}
	if len(notified.raised) != 1 {
		t.Errorf("notified %v, want one raise", notified.raised)
	}
	if sev := notified.severities[0]; sev != "CRITICAL" {
		t.Errorf("severity %q, want CRITICAL", sev)
	}
}

func TestRestoredNamesResolveTheAlertAndRaiseItAgainOnTheNextLoss(t *testing.T) {
	alerts := service.NewAlertingService(t.TempDir())
	notified := &changeRecorder{}
	watch := newInfraNamesAlerts(alerts, notified)

	watch.Missing("proj-a")
	watch.Present("proj-a")
	if got := openInfraNameAlerts(alerts, "proj-a"); got != 0 {
		t.Fatalf("%d open alerts after the names came back, want 0", got)
	}
	if len(notified.resolved) != 1 {
		t.Errorf("resolved notices %v, want one", notified.resolved)
	}
	watch.Missing("proj-a")
	if got := openInfraNameAlerts(alerts, "proj-a"); got != 1 {
		t.Errorf("%d open alerts after a second loss, want 1", got)
	}
}

func TestPresentNamesOfADatabaseNeverReportedCostNothing(t *testing.T) {
	alerts := service.NewAlertingService(t.TempDir())
	notified := &changeRecorder{}
	newInfraNamesAlerts(alerts, notified).Present("proj-ok")
	if len(notified.raised)+len(notified.resolved) != 0 {
		t.Errorf("a healthy database produced notices %+v", notified)
	}
}

func TestNoNotifierStillRecordsTheAlert(t *testing.T) {
	alerts := service.NewAlertingService(t.TempDir())
	newInfraNamesAlerts(alerts, nil).Missing("proj-a")
	if got := openInfraNameAlerts(alerts, "proj-a"); got != 1 {
		t.Errorf("%d open alerts, want 1", got)
	}
}

// Through the real admin mailer, wired as in production, the raise reaches the admins.
func TestMissingNamesAreMailedToAdminsByTheRealMailer(t *testing.T) {
	alerts := service.NewAlertingService(t.TempDir())
	sender := &mailSpy{}
	mailer := service.NewAdminAlertMail(service.AdminAlertMailConfig{
		Admins: oneAdmin{}, Sender: sender, From: "a@example.test", OpenAlerts: alerts.OpenPlatformMetrics})

	newInfraNamesAlerts(alerts, mailer).Missing("proj-a")

	if len(sender.sent) != 1 {
		t.Fatalf("%d mails sent, want 1", len(sender.sent))
	}
}

// memAlertStore stands for the alert table: it outlives the AlertingService that wrote to it.
type memAlertStore struct{ rows map[string]domain.Alert }

func (m *memAlertStore) SaveAlert(_ context.Context, alert *domain.Alert) error {
	m.rows[alert.ID] = *alert
	return nil
}

func (m *memAlertStore) GetActiveAlerts(context.Context) ([]domain.Alert, error) {
	var active []domain.Alert
	for _, row := range m.rows {
		if !row.Resolved {
			active = append(active, row)
		}
	}
	return active, nil
}

func (m *memAlertStore) GetActiveAlertsForProject(ctx context.Context, projectID string) ([]domain.Alert, error) {
	var matching []domain.Alert
	active, _ := m.GetActiveAlerts(ctx)
	for _, row := range active {
		if row.ProjectID == projectID {
			matching = append(matching, row)
		}
	}
	return matching, nil
}

func (m *memAlertStore) GetAlertHistory(context.Context, int) ([]domain.Alert, error) {
	return nil, nil
}

// An alert a previous run left open resolves when the names are found on the first read after a restart.
func TestAnAlertLeftOpenByAPreviousRunResolvesWhenNamesReturn(t *testing.T) {
	table := &memAlertStore{rows: map[string]domain.Alert{}}
	before := service.NewAlertingService(t.TempDir())
	before.SetStore(table)
	newInfraNamesAlerts(before, nil).Missing("proj-a")

	alerts := service.NewAlertingService(t.TempDir())
	alerts.SetStore(table)
	notified := &changeRecorder{}
	newInfraNamesAlerts(alerts, notified).Present("proj-a")

	if got := openInfraNameAlerts(alerts, "proj-a"); got != 0 {
		t.Errorf("%d alerts still open, want 0", got)
	}
	if len(notified.resolved) != 1 {
		t.Errorf("resolved notices %v, want one", notified.resolved)
	}
}

// failOnceStore fails the first read of the open alerts, as a database blip would.
type failOnceStore struct {
	*memAlertStore
	reads int
}

func (f *failOnceStore) GetActiveAlerts(ctx context.Context) ([]domain.Alert, error) {
	f.reads++
	if f.reads == 1 {
		return nil, errors.New("database unavailable")
	}
	return f.memAlertStore.GetActiveAlerts(ctx)
}

// A failed read of the open alerts is retried after the wait, not skipped for good and not retried on every read.
func TestAFailedReadOfOpenAlertsIsRetriedAfterTheWait(t *testing.T) {
	table := &failOnceStore{memAlertStore: &memAlertStore{rows: map[string]domain.Alert{}}}
	before := service.NewAlertingService(t.TempDir())
	before.SetStore(table.memAlertStore)
	newInfraNamesAlerts(before, nil).Missing("proj-a")

	alerts := service.NewAlertingService(t.TempDir())
	alerts.SetStore(table)
	now := time.Now()
	watch := newInfraNamesAlerts(alerts, nil)
	watch.now = func() time.Time { return now }

	watch.Present("proj-a")
	watch.Present("proj-a")
	if table.reads != 1 {
		t.Fatalf("%d reads: a failing database must not be read again before the wait", table.reads)
	}
	now = now.Add(infraNamesLoadRetry)
	watch.Present("proj-a")
	readsAfterRetry := table.reads
	watch.Present("proj-a")
	if table.reads != readsAfterRetry {
		t.Errorf("%d reads after a good read, want %d: the open alerts are read once", table.reads, readsAfterRetry)
	}
	if got := openInfraNameAlerts(alerts, "proj-a"); got != 0 {
		t.Errorf("%d alerts open after the retry, want 0", got)
	}
}
