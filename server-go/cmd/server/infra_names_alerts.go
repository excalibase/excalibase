package main

import (
	"context"
	"log"
	"strings"
	"sync"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/service"
)

const (
	// One metric per database, on a platform alert (no project id): the admin mail only
	// keeps platform alerts open when it flushes.
	infraNamesMissingMetric = "infraNamesMissing:"
	infraNamesNotifyTimeout = 30 * time.Second
	// infraNamesLoadRetry is how long a failed read of the open alerts waits before the next try.
	infraNamesLoadRetry = 30 * time.Second
)

// infraNamesAlerts raises one open CRITICAL admin alert, and one mail, per
// database whose stored infra names went missing: the store skips such a row,
// and without the alert that database would quietly miss backups, pauses,
// billing and cert renewal. The alert resolves when a read finds the names again.
type infraNamesAlerts struct {
	alerts   *service.AlertingService
	notifier service.AlertNotifier
	now      func() time.Time
	// mu is held across the mark and its alert call, so a Missing and a Present for one
	// database cannot leave the set and the alert table disagreeing.
	mu      sync.Mutex
	open    map[string]bool
	loaded  bool
	retryAt time.Time
}

func newInfraNamesAlerts(alerts *service.AlertingService, notifier service.AlertNotifier) *infraNamesAlerts {
	return &infraNamesAlerts{alerts: alerts, notifier: notifier, now: time.Now, open: map[string]bool{}}
}

func (a *infraNamesAlerts) Missing(projectID string) {
	a.change(projectID, true)
}

func (a *infraNamesAlerts) Present(projectID string) {
	a.change(projectID, false)
}

func (a *infraNamesAlerts) change(projectID string, missing bool) {
	a.mu.Lock()
	a.loadPersisted()
	if a.open[projectID] == missing {
		a.mu.Unlock()
		return
	}
	if missing {
		a.open[projectID] = true
	} else {
		delete(a.open, projectID)
	}
	change := a.track(projectID, missing)
	a.mu.Unlock()
	a.notify(change)
}

// loadPersisted adopts the alerts a previous run left open, so names restored across a
// restart still resolve them. A failed read is retried, at most once per
// infraNamesLoadRetry and logged once per try; the caller holds mu.
func (a *infraNamesAlerts) loadPersisted() {
	if a.loaded || a.now().Before(a.retryAt) {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), infraNamesNotifyTimeout)
	defer cancel()
	metrics, err := a.alerts.OpenPlatformMetrics(ctx)
	if err != nil {
		a.retryAt = a.now().Add(infraNamesLoadRetry)
		log.Printf("WARN: read open infra-name alerts, retrying in %s: %v", infraNamesLoadRetry, err)
		return
	}
	for metric := range metrics {
		if projectID, ok := strings.CutPrefix(metric, infraNamesMissingMetric); ok {
			a.open[projectID] = true
		}
	}
	a.loaded = true
}

func (a *infraNamesAlerts) track(projectID string, breached bool) service.AlertChange {
	return a.alerts.Track("", infraNamesMissingMetric+projectID, breached, func() domain.Alert {
		return domain.Alert{
			ID:       "infra-names-missing-" + projectID,
			Severity: "CRITICAL",
			Message:  "Database " + projectID + " has no stored infrastructure names and is skipped by every sweep until they are restored.",
		}
	})
}

func (a *infraNamesAlerts) notify(change service.AlertChange) {
	if a.notifier == nil || (change.Raised == nil && change.Resolved == nil) {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), infraNamesNotifyTimeout)
	defer cancel()
	a.notifier.Notify(ctx, change)
}
