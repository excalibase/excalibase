package service

import (
	"context"
	"strings"
	"testing"
	"time"
)

type recordedAlertChanges struct{ changes []AlertChange }

func (r *recordedAlertChanges) Notify(_ context.Context, change AlertChange) {
	r.changes = append(r.changes, change)
}

func TestBehaviourBlindAlert_RaisesOnceWhileBlindAndResolvesWhenItSeesAgain(t *testing.T) {
	alerts := NewAlertingService(t.TempDir())
	notifier := &recordedAlertChanges{}
	blind := NewBehaviourBlindAlert(alerts, notifier, func() time.Time { return time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC) })
	ctx := context.Background()

	blind.SetBlind(ctx, false, "")
	if len(alerts.GetActiveAlerts()) != 0 || len(notifier.changes) != 0 {
		t.Fatal("seeing clearly raises nothing")
	}
	blind.SetBlind(ctx, true, "behaviour detection failed at history")
	blind.SetBlind(ctx, true, "behaviour detection failed at history")
	open := alerts.GetActiveAlerts()
	if len(open) != 1 || open[0].Metric != BehaviourBlindMetric || open[0].Severity != "CRITICAL" || !strings.Contains(open[0].Message, "failed at history") {
		t.Fatalf("open = %+v", open)
	}
	if len(notifier.changes) != 1 || notifier.changes[0].Raised == nil {
		t.Fatalf("one raise, one notice: %+v", notifier.changes)
	}
	blind.SetBlind(ctx, false, "")
	if len(alerts.GetActiveAlerts()) != 0 || len(notifier.changes) != 2 || notifier.changes[1].Resolved == nil {
		t.Fatalf("resolved: %+v", notifier.changes)
	}
}

func TestBehaviourBlindAlert_WorksWithoutANotifier(t *testing.T) {
	alerts := NewAlertingService(t.TempDir())
	NewBehaviourBlindAlert(alerts, nil, time.Now).SetBlind(context.Background(), true, "x")
	if len(alerts.GetActiveAlerts()) != 1 {
		t.Fatal("the alert is recorded even when nobody is mailed")
	}
}
