package service

import (
	"context"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// Metric prefixes of the platform alerts an automatic retry raises once it has
// failed too often (EXC-873). One alert per project and prefix.
const (
	StuckRetryMetricPrefix    = "selfheal.stuck:"
	RollbackRetryMetricPrefix = "selfheal.retry:"
)

// DefaultRetryAlertAfter is how many failed automatic attempts hand a project
// to staff.
const DefaultRetryAlertAfter = 5

// RetryEscalator turns an automatic retry that keeps failing into a platform
// alert, mailed to the platform admins like the backup-credential alert. The
// customer is told the platform is retrying; staff are told when it cannot.
// A nil escalator does nothing.
type RetryEscalator struct {
	alerts   *AlertingService
	notifier AlertNotifier
	after    int
	now      func() time.Time
	// orgDeletesOpen reads the organisations whose delete was ordered longer ago and is not through; nil has none.
	orgDeletesOpen func(ctx context.Context, longerThan time.Duration) ([]string, error)
	// orgDeletesOrdered reads all of them, however young the order is.
	orgDeletesOrdered func(ctx context.Context) ([]string, error)
}

// NewRetryEscalator raises an alert once a project has failed after attempts.
// It is nil without an alert service, which every caller treats as off.
func NewRetryEscalator(alerts *AlertingService, notifier AlertNotifier, after int) *RetryEscalator {
	if alerts == nil {
		return nil
	}
	if after <= 0 {
		after = DefaultRetryAlertAfter
	}
	return &RetryEscalator{alerts: alerts, notifier: notifier, after: after, now: time.Now}
}

// Failed records that attempts have failed so far; at the limit it raises the
// alert, once, and keeps it open until Reconcile closes it.
func (e *RetryEscalator) Failed(ctx context.Context, prefix, projectID, what string, attempts int) {
	if e == nil || attempts < e.after {
		return
	}
	now := e.now()
	change := e.alerts.Track("", prefix+projectID, true, func() domain.Alert {
		return domain.Alert{
			ID: fmt.Sprintf("%s%s-%d", prefix, projectID, now.UnixNano()), Severity: "CRITICAL",
			Message:   fmt.Sprintf("The automatic %s of project %s has failed %d times. It keeps retrying; it needs a person. The cause is in the server log", what, projectID, attempts),
			Timestamp: &domain.FlexTime{Time: now},
		}
	})
	e.notify(ctx, change)
}

// Reconcile closes every open alert under prefix whose project is not in
// failing: it recovered, or it is gone.
func (e *RetryEscalator) Reconcile(ctx context.Context, prefix string, failing map[string]bool) {
	if e == nil {
		return
	}
	for _, open := range e.alerts.GetActiveAlerts() {
		project, ours := strings.CutPrefix(open.Metric, prefix)
		if open.ProjectID != "" || !ours || failing[project] {
			continue
		}
		e.notify(ctx, e.alerts.Track("", open.Metric, false, nil))
	}
}

func (e *RetryEscalator) notify(ctx context.Context, change AlertChange) {
	if e.notifier != nil && (change.Raised != nil || change.Resolved != nil) {
		e.notifier.Notify(ctx, change)
	}
}

// unverifiedRestorePrefix keys the alert of a restore that left a database nobody could check.
const unverifiedRestorePrefix = "restore-unverified:"

// DatabaseUnverified raises the alert at once. See RestoreAlerter.
func (e *RetryEscalator) DatabaseUnverified(ctx context.Context, projectID string) {
	e.restoreAlert(ctx, projectID, "A restore of project %s failed and its database could not be checked. It needs a person. The cause is in the server log")
}

func (e *RetryEscalator) restoreAlert(ctx context.Context, projectID, message string) {
	e.raise(ctx, unverifiedRestorePrefix, projectID, message)
}

func (e *RetryEscalator) raise(ctx context.Context, prefix, projectID, message string) {
	if e == nil {
		return
	}
	now := e.now()
	e.notify(ctx, e.alerts.Track("", prefix+projectID, true, func() domain.Alert {
		return domain.Alert{
			ID: fmt.Sprintf("%s%s-%d", prefix, projectID, now.UnixNano()), Severity: "CRITICAL",
			Message:   fmt.Sprintf(message, projectID),
			Timestamp: &domain.FlexTime{Time: now},
		}
	}))
}

// DatabaseUncopiable raises the same alert, saying that the project stays
// stuck. See RestoreAlerter.
func (e *RetryEscalator) DatabaseUncopiable(ctx context.Context, projectID string) {
	e.restoreAlert(ctx, projectID, "A restore of project %s is refused: the database there cannot be copied and is not replaced without a copy. "+
		"Every further try is refused until a person acts. The cause is in the server log")
}

// DatabaseUnopened raises the same alert, saying that the database is closed.
// See RestoreAlerter.
func (e *RetryEscalator) DatabaseUnopened(ctx context.Context, projectID string) {
	e.restoreAlert(ctx, projectID, "A restore of project %s replaced nothing and its database could not be opened again. "+
		"It is closed to its customer. The cause is in the server log")
}

// runtimeRolloutPrefix keys the alert of a function runtime whose new pod does not become ready.
const runtimeRolloutPrefix = "runtime-rollout:"

// RuntimeRolloutStuck raises that alert, once (EXC-1290).
func (e *RetryEscalator) RuntimeRolloutStuck(ctx context.Context, projectID string) {
	e.raise(ctx, runtimeRolloutPrefix, projectID, "The function runtime of project %s did not finish updating: its new pod is not ready, "+
		"and calls stay on the earlier one where that is safe. It needs a person. The cause is in the server log")
}

// RuntimeRolledOut closes that alert.
func (e *RetryEscalator) RuntimeRolledOut(ctx context.Context, projectID string) {
	if e == nil {
		return
	}
	e.notify(ctx, e.alerts.Track("", runtimeRolloutPrefix+projectID, false, nil))
}

// captureDownPrefix keys the alert of a restored project whose change capture,
// and so its realtime, does not start.
const captureDownPrefix = "restore-capture:"

// CaptureDown raises that alert, once. See RestoreAlerter.
func (e *RetryEscalator) CaptureDown(ctx context.Context, projectID string) {
	e.raise(ctx, captureDownPrefix, projectID, "A restore of project %s finished but its change capture does not start, so it has no realtime. "+
		"It keeps retrying; it needs a person. The cause is in the server log")
}

// CaptureRunning closes the capture alert of every project not in down.
func (e *RetryEscalator) CaptureRunning(ctx context.Context, down map[string]bool) {
	e.Reconcile(ctx, captureDownPrefix, down)
}

// DatabaseVerified closes that alert once a restore has replaced the database.
func (e *RetryEscalator) DatabaseVerified(ctx context.Context, projectID string) {
	if e == nil {
		return
	}
	e.notify(ctx, e.alerts.Track("", unverifiedRestorePrefix+projectID, false, nil))
}

// openDeletionPrefix keys the alert of a deletion that began and does not end.
const openDeletionPrefix = "deletion-open:"

// DeletionOpen raises that alert, once; Reconcile closes it.
func (e *RetryEscalator) DeletionOpen(ctx context.Context, projectID string) {
	e.raise(ctx, openDeletionPrefix, projectID, "The deletion of project %s began over an hour ago and is not finished. "+
		"It keeps retrying; it needs a person. The cause is in the server log")
}

// openOrgDeletionPrefix keys the alert of an organisation's delete that staff ordered and that does not end.
const openOrgDeletionPrefix = "org-deletion-open:"

// SetOrgDeletesOpen wires where those deletes are read.
func (e *RetryEscalator) SetOrgDeletesOpen(open func(ctx context.Context, longerThan time.Duration) ([]string, error),
	ordered func(ctx context.Context) ([]string, error)) {
	if e != nil {
		e.orgDeletesOpen, e.orgDeletesOrdered = open, ordered
	}
}

// tellOpenOrgDeletes raises that alert, once for each, and closes it when the organisation is gone or its owner released.
func (e *RetryEscalator) tellOpenOrgDeletes(ctx context.Context) {
	if e == nil || e.orgDeletesOpen == nil {
		return
	}
	ids, err := e.orgDeletesOpen(ctx, openDeletionAlertAfter)
	if err != nil {
		log.Printf("ERROR: org deletes: read the ones that stay open: %v", err)
		return // not read is not "none": an open alert stays
	}
	// Any order keeps an alert open, also one that a second click made young again: the organisation is still there.
	ordered, err := e.orgDeletesOrdered(ctx)
	if err != nil {
		log.Printf("ERROR: org deletes: read the ones that are ordered: %v", err)
		return
	}
	open := map[string]bool{}
	for _, id := range ordered {
		open[id] = true
	}
	for _, id := range ids {
		e.raise(ctx, openOrgDeletionPrefix, id, "The deletion of organisation %s was ordered over an hour ago and is not finished. "+
			"It keeps retrying; it needs a person. The cause is in the server log")
	}
	e.Reconcile(ctx, openOrgDeletionPrefix, open)
}
