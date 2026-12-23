package service

import (
	"context"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/excalibase/provisioning-poc/internal/accountdelete"
	"github.com/excalibase/provisioning-poc/internal/domain"
)

// The platform alerts of an account deletion that cannot finish (EXC-1127). One alert per account and phase,
// keyed "<kind>:<user id>" so the admin mail groups them by kind, as it does the per-project ones. Each is raised
// with AlertingService.Track, mailed to the platform admins when raised, and closed, with a resolve notice, once
// the deletion is gone from the stuck list: the account was purged, or the holder's deletion was cancelled.
const (
	// AccountDeletionStuckMetric: a deletion is more than a day past due.
	AccountDeletionStuckMetric = "platform.account_deletion_stuck"
	// AccountDeletionDeadlineMetric: 18 days since the request, 2 days before the personal-data deadline.
	AccountDeletionDeadlineMetric = "platform.account_deletion_deadline"
	// AccountDeletionOverdueMetric: 20 days since the request; the deadline has passed.
	AccountDeletionOverdueMetric = "platform.account_deletion_deadline_passed"
)

// accountDeletionWarning is the severity of a deletion that is only late; the deadline phases are critical.
const accountDeletionWarning = "WARNING"

// accountDeletionKinds are the metrics in the order of their phase, each with the phase from which it is raised.
var accountDeletionKinds = []struct {
	metric   string
	from     accountdelete.Phase
	severity string
}{
	{AccountDeletionStuckMetric, accountdelete.PhaseStuck, accountDeletionWarning},
	{AccountDeletionDeadlineMetric, accountdelete.PhaseDeadlineNear, alertSeverityCritical},
	{AccountDeletionOverdueMetric, accountdelete.PhaseDeadlinePassed, alertSeverityCritical},
}

// AccountDeletionAlerts raises and closes the alerts of stuck account deletions. The sweep's leader calls it each
// pass, so one replica raises them.
type AccountDeletionAlerts struct {
	alerts   *AlertingService
	notifier AlertNotifier
	now      func() time.Time
}

// NewAccountDeletionAlerts builds the alerts; a nil notifier only records them.
func NewAccountDeletionAlerts(alerts *AlertingService, notifier AlertNotifier) *AccountDeletionAlerts {
	return &AccountDeletionAlerts{alerts: alerts, notifier: notifier, now: time.Now}
}

// SyncStuck raises the alert of each phase every listed deletion has reached, and closes the alerts of the
// deletions that are not listed. An alert holds no address: it outlives the account it is about.
func (a *AccountDeletionAlerts) SyncStuck(ctx context.Context, stuck []accountdelete.Stuck) {
	if a.alerts == nil {
		return
	}
	wanted := map[string]bool{}
	for _, item := range stuck {
		for _, kind := range accountDeletionKinds {
			metric := kind.metric + ":" + item.UserID
			reached := item.Phase() >= kind.from
			wanted[metric] = reached
			a.notify(ctx, a.alerts.Track("", metric, reached, func() domain.Alert { return a.build(kind.metric, kind.severity, item) }))
		}
	}
	a.closeFinished(ctx, wanted)
}

// closeFinished closes the open alert of every deletion that is no longer stuck. A failed read of the open alerts
// closes nothing: it says nothing about whether the deletions finished.
func (a *AccountDeletionAlerts) closeFinished(ctx context.Context, listed map[string]bool) {
	open, err := a.alerts.OpenPlatformMetrics(ctx)
	if err != nil {
		log.Printf("WARN: account deletion alerts: open alerts unreadable, none closed: %v", err)
		return
	}
	var gone []string
	for metric := range open {
		if _, ours := accountDeletionKind(metric); ours && !listed[metric] {
			gone = append(gone, metric)
		}
	}
	if len(gone) == 0 {
		return
	}
	closing := map[string]bool{}
	for _, metric := range gone {
		closing[metric] = true
	}
	for _, alert := range a.alerts.ResolveOpenPlatform(func(alert domain.Alert) bool { return closing[alert.Metric] }) {
		a.notify(ctx, AlertChange{Resolved: &alert})
	}
}

// accountDeletionKind says a metric is one of these alerts, "<kind>:<user id>".
func accountDeletionKind(metric string) (string, bool) {
	kind, _, found := strings.Cut(metric, ":")
	if !found {
		return "", false
	}
	for _, known := range accountDeletionKinds {
		if known.metric == kind {
			return kind, true
		}
	}
	return "", false
}

func (a *AccountDeletionAlerts) notify(ctx context.Context, change AlertChange) {
	if a.notifier != nil && (change.Raised != nil || change.Resolved != nil) {
		a.notifier.Notify(ctx, change)
	}
}

func (a *AccountDeletionAlerts) build(kind, severity string, item accountdelete.Stuck) domain.Alert {
	now := a.now()
	how := "scheduled"
	if item.DeleteNow {
		how = "delete-now"
	}
	due := fmt.Sprintf("due %s) is still not deleted, %s past due", item.DueAt.UTC().Format(time.RFC3339), shortDuration(item.PastDue))
	if item.LinkOwed {
		due = "no countdown until its cancel link is mailed) is still not deleted"
	}
	return domain.Alert{
		ID: fmt.Sprintf("account-deletion-%s-%d", item.UserID, now.UnixNano()), Severity: severity, Timestamp: &domain.FlexTime{Time: now},
		Message: fmt.Sprintf("%s. The account %s asked %s ago (%s, %s. Blocked by: %s. Personal-data deadline %s.",
			headline(kind, item), item.UserID, shortDuration(item.Age), how, due,
			item.BlockerLabels(), item.DeadlineAt().UTC().Format(time.DateOnly)),
	}
}

// headline is the first sentence: what phase the deletion is in.
func headline(kind string, item accountdelete.Stuck) string {
	switch kind {
	case AccountDeletionDeadlineMetric:
		return fmt.Sprintf("Personal data deadline in %d days: an account deletion is not done", item.DaysLeft())
	case AccountDeletionOverdueMetric:
		return "Personal data deadline PASSED: an account deletion is not done after 20 days"
	}
	return "An account deletion cannot finish"
}

// shortDuration is a duration in whole hours, or in days from two days on.
func shortDuration(d time.Duration) string {
	if d >= 48*time.Hour {
		return fmt.Sprintf("%d days", int(d/(24*time.Hour)))
	}
	return fmt.Sprintf("%d hours", int(d/time.Hour))
}
