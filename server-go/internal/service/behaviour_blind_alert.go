package service

import (
	"context"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// BehaviourBlindMetric is the platform alert's metric while behaviour detection cannot see.
const BehaviourBlindMetric = "behaviour.detection"

// BehaviourBlindAlert raises a platform alert while behaviour detection is
// blind (a failed run, or a ledger that cannot be written) and resolves it on
// the first run that sees (EXC-844).
type BehaviourBlindAlert struct {
	alerts   *AlertingService
	notifier AlertNotifier
	now      func() time.Time
}

func NewBehaviourBlindAlert(alerts *AlertingService, notifier AlertNotifier, now func() time.Time) *BehaviourBlindAlert {
	return &BehaviourBlindAlert{alerts: alerts, notifier: notifier, now: now}
}

// SetBlind keeps one open alert while blind is true; detail is its message.
func (b *BehaviourBlindAlert) SetBlind(ctx context.Context, blind bool, detail string) {
	now := b.now()
	change := b.alerts.Track("", BehaviourBlindMetric, blind, func() domain.Alert {
		return domain.Alert{
			ID: "behaviour.detection-" + now.UTC().Format("20060102T150405"), Severity: alertSeverityCritical,
			Message:   detail + ": no app is being checked for abuse until it recovers",
			Timestamp: &domain.FlexTime{Time: now},
		}
	})
	if b.notifier != nil && (change.Raised != nil || change.Resolved != nil) {
		b.notifier.Notify(ctx, change)
	}
}
