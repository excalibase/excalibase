package service

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/accountdelete"
	"github.com/excalibase/provisioning-poc/internal/domain"
)

type changeLog struct{ changes []AlertChange }

func (c *changeLog) Notify(_ context.Context, change AlertChange) {
	c.changes = append(c.changes, change)
}

func (c *changeLog) raised() []domain.Alert {
	var out []domain.Alert
	for _, change := range c.changes {
		if change.Raised != nil {
			out = append(out, *change.Raised)
		}
	}
	return out
}

func (c *changeLog) resolved() []domain.Alert {
	var out []domain.Alert
	for _, change := range c.changes {
		if change.Resolved != nil {
			out = append(out, *change.Resolved)
		}
	}
	return out
}

func stuckDeletion(user string, age time.Duration) accountdelete.Stuck {
	asked := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	return accountdelete.Stuck{UserID: user, Email: user + "@example.test", DeleteNow: true, RequestedAt: asked, DueAt: asked,
		PastDue: age, Age: age, Blockers: []accountdelete.Blocker{{Kind: accountdelete.BlockerProject, ProjectID: "prj-shop", ProjectName: "Shop",
			OrgID: "org-1", OrgName: "Mine", Status: "DELETING", Failure: "namespace stuck terminating"}}}
}

func openDeletionAlerts(alerts *AlertingService) map[string]domain.Alert {
	open := map[string]domain.Alert{}
	for _, alert := range alerts.GetActiveAlerts() {
		if strings.HasPrefix(alert.Metric, "platform.account_deletion") {
			open[alert.Metric] = alert
		}
	}
	return open
}

func TestSyncStuck_RaisesOneAlertThatNamesTheBlockerAndHoldsNoAddress(t *testing.T) {
	alerts, log := NewAlertingService(t.TempDir()), &changeLog{}
	sync := NewAccountDeletionAlerts(alerts, log)
	sync.SyncStuck(context.Background(), []accountdelete.Stuck{stuckDeletion("u-1", 30*time.Hour)})
	sync.SyncStuck(context.Background(), []accountdelete.Stuck{stuckDeletion("u-1", 31*time.Hour)})
	open := openDeletionAlerts(alerts)
	alert, ok := open[AccountDeletionStuckMetric+":u-1"]
	if len(open) != 1 || !ok || alert.ProjectID != "" || alert.Severity != "WARNING" {
		t.Fatalf("open %+v, want one platform WARNING alert, not raised twice", open)
	}
	if len(log.raised()) != 1 {
		t.Fatalf("raised %d times, want once (the admin mail is sent on a raise)", len(log.raised()))
	}
	for _, want := range []string{"u-1", "Shop", "prj-shop", "Mine", "namespace stuck terminating", "delete-now", "2026-12-21"} {
		if !strings.Contains(alert.Message, want) {
			t.Errorf("message %q lacks %q", alert.Message, want)
		}
	}
	if strings.Contains(alert.Message, "example.test") {
		t.Errorf("message %q holds the holder's address, which an alert keeps after the account is gone", alert.Message)
	}
}

func TestSyncStuck_TheDeadlineAlertsComeAtEighteenAndTwentyDays(t *testing.T) {
	alerts, log := NewAlertingService(t.TempDir()), &changeLog{}
	sync := NewAccountDeletionAlerts(alerts, log)
	ctx := context.Background()
	sync.SyncStuck(ctx, []accountdelete.Stuck{stuckDeletion("u-1", 18*24*time.Hour-time.Minute)})
	if open := openDeletionAlerts(alerts); len(open) != 1 {
		t.Fatalf("at 17 days 23 hours: %v, want the stuck alert only", open)
	}
	sync.SyncStuck(ctx, []accountdelete.Stuck{stuckDeletion("u-1", 18*24*time.Hour)})
	near, ok := openDeletionAlerts(alerts)[AccountDeletionDeadlineMetric+":u-1"]
	if !ok || near.Severity != "CRITICAL" || !strings.Contains(near.Message, "Personal data deadline in 2 days") {
		t.Fatalf("at 18 days: %+v, want a CRITICAL alert that says the personal data deadline is in 2 days", near)
	}
	sync.SyncStuck(ctx, []accountdelete.Stuck{stuckDeletion("u-1", 20*24*time.Hour)})
	passed, ok := openDeletionAlerts(alerts)[AccountDeletionOverdueMetric+":u-1"]
	if !ok || passed.Severity != "CRITICAL" || !strings.Contains(passed.Message, "PASSED") {
		t.Fatalf("at 20 days: %+v, want a CRITICAL alert that says the deadline passed", passed)
	}
	if len(log.raised()) != 3 {
		t.Fatalf("raised %d alerts over the three phases, want 3", len(log.raised()))
	}
}

func TestSyncStuck_AFinishedDeletionClosesItsAlertsAndOnlyItsOwn(t *testing.T) {
	alerts, log := NewAlertingService(t.TempDir()), &changeLog{}
	sync := NewAccountDeletionAlerts(alerts, log)
	ctx := context.Background()
	other := domain.Alert{ID: "other-1", Severity: "CRITICAL", Message: "something else", Metric: ContainerParityMetric}
	alerts.AddAlert(other)
	sync.SyncStuck(ctx, []accountdelete.Stuck{stuckDeletion("u-1", 19*24*time.Hour), stuckDeletion("u-2", 30*time.Hour)})
	if open := openDeletionAlerts(alerts); len(open) != 3 {
		t.Fatalf("open %v, want u-1's stuck and deadline alerts and u-2's stuck alert", open)
	}
	sync.SyncStuck(ctx, []accountdelete.Stuck{stuckDeletion("u-2", 31*time.Hour)})
	open := openDeletionAlerts(alerts)
	if _, ok := open[AccountDeletionStuckMetric+":u-2"]; len(open) != 1 || !ok {
		t.Fatalf("open %v after u-1 finished, want u-2's alert alone", open)
	}
	if len(log.resolved()) != 2 {
		t.Fatalf("resolved %d, want u-1's two alerts closed with a notice", len(log.resolved()))
	}
	found := false
	for _, a := range alerts.GetActiveAlerts() {
		found = found || a.Metric == ContainerParityMetric
	}
	if !found {
		t.Fatal("an alert of another kind was closed")
	}
}

func TestSyncStuck_AnEmptyListClosesEverything(t *testing.T) {
	alerts := NewAlertingService(t.TempDir())
	sync := NewAccountDeletionAlerts(alerts, nil)
	sync.SyncStuck(context.Background(), []accountdelete.Stuck{stuckDeletion("u-1", 30*time.Hour)})
	sync.SyncStuck(context.Background(), nil)
	if open := openDeletionAlerts(alerts); len(open) != 0 {
		t.Fatalf("open %v after the deletion finished", open)
	}
}

func TestSyncStuck_WithoutAServiceItDoesNothing(t *testing.T) {
	NewAccountDeletionAlerts(nil, nil).SyncStuck(context.Background(), []accountdelete.Stuck{stuckDeletion("u-1", 30*time.Hour)})
}

func TestSyncStuck_NoBlockerNamedSaysSoInsteadOfBlank(t *testing.T) {
	alerts := NewAlertingService(t.TempDir())
	item := stuckDeletion("u-1", 30*time.Hour)
	item.Blockers = nil
	NewAccountDeletionAlerts(alerts, nil).SyncStuck(context.Background(), []accountdelete.Stuck{item})
	alert := openDeletionAlerts(alerts)[AccountDeletionStuckMetric+":u-1"]
	if !strings.Contains(alert.Message, "nothing the platform can name") {
		t.Fatalf("message %q", alert.Message)
	}
}

// memoryAlertStore is the alerts table; reading every open alert can be made to fail, as a dropped connection does.
type memoryAlertStore struct {
	rows       map[string]domain.Alert
	failActive bool
}

func (m *memoryAlertStore) SaveAlert(_ context.Context, alert *domain.Alert) error {
	m.rows[alert.ID] = *alert
	return nil
}

func (m *memoryAlertStore) open(project string, all bool) []domain.Alert {
	var out []domain.Alert
	for _, alert := range m.rows {
		if !alert.Resolved && (all || alert.ProjectID == project) {
			out = append(out, alert)
		}
	}
	return out
}

func (m *memoryAlertStore) GetActiveAlerts(context.Context) ([]domain.Alert, error) {
	if m.failActive {
		return nil, errors.New("connection reset")
	}
	return m.open("", true), nil
}

func (m *memoryAlertStore) GetActiveAlertsForProject(_ context.Context, project string) ([]domain.Alert, error) {
	return m.open(project, false), nil
}

func (m *memoryAlertStore) GetAlertHistory(context.Context, int) ([]domain.Alert, error) {
	return nil, nil
}

func TestSyncStuck_AnUnreadableAlertTableClosesNothing(t *testing.T) {
	store := &memoryAlertStore{rows: map[string]domain.Alert{}}
	alerts := NewAlertingService(t.TempDir())
	alerts.SetStore(store)
	log := &changeLog{}
	sync := NewAccountDeletionAlerts(alerts, log)
	sync.SyncStuck(context.Background(), []accountdelete.Stuck{stuckDeletion("u-1", 30*time.Hour)})
	if len(store.open("", true)) != 1 {
		t.Fatalf("rows %+v, want the alert saved", store.rows)
	}
	store.failActive = true
	sync.SyncStuck(context.Background(), nil)
	store.failActive = false
	if len(store.open("", true)) != 1 || len(log.resolved()) != 0 {
		t.Fatalf("open %v, resolved %v: a table that could not be read says nothing about the deletion, so nothing is closed", store.open("", true), log.resolved())
	}
	sync.SyncStuck(context.Background(), nil)
	if len(store.open("", true)) != 0 || len(log.resolved()) != 1 {
		t.Fatalf("open %v, resolved %v: once the table reads again the finished deletion's alert closes", store.open("", true), log.resolved())
	}
}
