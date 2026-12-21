package service

import (
	"context"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

const (
	expiryIDFormat     = "%s%s-%d"
	expiryMetricPrefix = "backup.expiry:"
	// expiryReadEvery is how often the secrets are read: a login's life is hours, so a read a minute
	// would only load the Kubernetes API.
	expiryReadEvery = 5 * time.Minute
)

// BackupCredentialExpiryMonitor raises a platform alert for a project whose backup login is still
// unrenewed long after the renewer should have replaced it (EXC-1061). The renewer's own alert
// covers a renewal that fails; this covers a renewer that does not run at all (no replica leads, a
// crash loop, a pass stuck on the database), which fails at nothing it could report, and which
// otherwise shows only once the login has expired and uploads have stopped. It reads each Secret's
// own expiry, so it depends on nothing the renewer holds, and it runs on the metrics loop under its
// own leader lock. A login is late when less than half the renewal window is left: it
// is renewed when the window opens, so that is half a window of missed passes.
type BackupCredentialExpiryMonitor struct {
	instances   storage.InstanceStore
	kube        k8s.KubeClient
	alerts      *AlertingService
	notifier    AlertNotifier
	renewWithin time.Duration
	now         func() time.Time
	lastRead    time.Time
}

func NewBackupCredentialExpiryMonitor(instances storage.InstanceStore, kube k8s.KubeClient, alerts *AlertingService, renewWithin time.Duration, now func() time.Time) *BackupCredentialExpiryMonitor {
	return &BackupCredentialExpiryMonitor{instances: instances, kube: kube, alerts: alerts, renewWithin: renewWithin, now: now}
}

// SetNotifier sends every raised or resolved alert on; without one it is only recorded.
func (m *BackupCredentialExpiryMonitor) SetNotifier(notifier AlertNotifier) { m.notifier = notifier }

// Sample checks once. A project list or a secret that cannot be read raises and resolves nothing.
func (m *BackupCredentialExpiryMonitor) Sample(ctx context.Context) {
	now := m.now()
	if !m.lastRead.IsZero() && now.Sub(m.lastRead) < expiryReadEvery {
		return
	}
	m.lastRead = now
	instances, err := m.instances.FindAll()
	if err != nil {
		log.Printf("ERROR: backup credential expiry: list projects: %v", err)
		return
	}
	watched := map[string]bool{}
	for _, inst := range instances {
		if !archivesToObjectStore(inst) {
			continue
		}
		watched[inst.ProjectID] = true
		expiry, ok := m.expiryOf(ctx, inst)
		if ok {
			m.track(ctx, inst.ProjectID, expiry, now)
		}
	}
	m.resolveGone(ctx, watched)
}

// expiryOf is when the project's login stops working; false when it cannot be read this time.
func (m *BackupCredentialExpiryMonitor) expiryOf(ctx context.Context, inst *domain.DatabaseInstance) (time.Time, bool) {
	data, err := m.kube.GetSecret(ctx, inst.Namespace, credentialsOf(inst).secret)
	if err != nil {
		return time.Time{}, false
	}
	expiry, err := k8s.BackupCredentialsExpiry(data)
	if err != nil {
		log.Printf("ERROR: backup credential expiry: project %s: %v", inst.ProjectID, err)
		return time.Time{}, false
	}
	return expiry, true
}

func (m *BackupCredentialExpiryMonitor) track(ctx context.Context, project string, expiry, now time.Time) {
	left := expiry.Sub(now)
	late := left < m.renewWithin/2
	change := m.alerts.Track("", expiryMetricPrefix+project, late, func() domain.Alert {
		return domain.Alert{
			ID: fmt.Sprintf(expiryIDFormat, expiryMetricPrefix, project, now.UnixNano()), Severity: alertSeverityCritical,
			Message:   describeExpiry(project, left),
			Timestamp: &domain.FlexTime{Time: now},
		}
	})
	m.notify(ctx, change)
}

func describeExpiry(project string, left time.Duration) string {
	if left <= 0 {
		return fmt.Sprintf("The backup credential of project %s expired %s ago and was not renewed, so its WAL archiving has stopped and the unarchived WAL is filling its disk. Check that the platform's backup renewer is running and leading",
			project, (-left).Round(time.Minute))
	}
	return fmt.Sprintf("The backup credential of project %s has %s left and was not renewed when it should have been; its WAL archiving stops when it expires. Check that the platform's backup renewer is running and leading",
		project, left.Round(time.Minute))
}

// resolveGone closes the alert of a project that no longer archives (deleted, backups off).
func (m *BackupCredentialExpiryMonitor) resolveGone(ctx context.Context, watched map[string]bool) {
	for _, open := range m.alerts.GetActiveAlerts() {
		project, ours := strings.CutPrefix(open.Metric, expiryMetricPrefix)
		if open.ProjectID == "" && ours && !watched[project] {
			m.notify(ctx, m.alerts.Track("", open.Metric, false, nil))
		}
	}
}

func (m *BackupCredentialExpiryMonitor) notify(ctx context.Context, change AlertChange) {
	if m.notifier != nil && (change.Raised != nil || change.Resolved != nil) {
		m.notifier.Notify(ctx, change)
	}
}
