package service

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

func expiryLab(t *testing.T) (*renewalLab, *AlertingService, *walNotifier, *BackupCredentialExpiryMonitor) {
	t.Helper()
	lab := newRenewalLab(t)
	alerts := NewAlertingService(t.TempDir())
	notifier := &walNotifier{}
	monitor := NewBackupCredentialExpiryMonitor(lab.store, lab.mock, alerts, 6*time.Hour, func() time.Time { return lab.now })
	monitor.SetNotifier(notifier)
	monitor.startupGrace = 0
	return lab, alerts, notifier, monitor
}

// EXC-1061: the renewer can be silent (no leader, a crash loop, a hung pass) without failing at
// anything it could report. A login that is still unrenewed well past its renewal time is raised
// from the Secret itself, with no help from the renewer.
func TestExpiryMonitor_RaisesForALoginTheRenewerLeftPastItsTimeAndResolvesWhenRenewed(t *testing.T) {
	lab, alerts, notifier, monitor := expiryLab(t)
	lab.project(t, "stale", "ACTIVE", lab.now.Add(2*time.Hour))   // should have been renewed 4 hours ago
	lab.project(t, "healthy", "ACTIVE", lab.now.Add(5*time.Hour)) // renewal is not even due yet
	lab.project(t, "lapsed", "ACTIVE", lab.now.Add(-time.Hour))   // already expired
	ctx := context.Background()

	monitor.Sample(ctx)
	open := map[string]string{}
	for _, alert := range alerts.GetActiveAlerts() {
		open[alert.Metric] = alert.Message
	}
	if len(open) != 2 || open["backup.expiry:stale"] == "" || open["backup.expiry:lapsed"] == "" {
		t.Fatalf("open alerts %v, want stale and lapsed only", open)
	}
	if !strings.Contains(open["backup.expiry:lapsed"], "expired") {
		t.Errorf("the lapsed login's message does not say it expired: %q", open["backup.expiry:lapsed"])
	}
	if len(notifier.changes) != 2 {
		t.Fatalf("notified %d times, want one raise per project", len(notifier.changes))
	}
	lab.now = lab.now.Add(expiryReadEvery)
	monitor.Sample(ctx)
	if len(notifier.changes) != 2 {
		t.Fatalf("a second pass over the same logins notified again: %d", len(notifier.changes))
	}

	lab.renewer.RenewDue(ctx)
	lab.now = lab.now.Add(expiryReadEvery)
	monitor.Sample(ctx)
	if left := alerts.GetActiveAlerts(); len(left) != 0 {
		t.Fatalf("still open after the renewal: %+v", left)
	}
}

func TestExpiryMonitor_WatchesPausedAndDeletionGraceProjectsToo(t *testing.T) {
	lab, alerts, _, monitor := expiryLab(t)
	lab.project(t, "paused", string(domain.StatusPaused), lab.now.Add(time.Hour))
	lab.project(t, "grace", string(domain.StatusPendingDeletion), lab.now.Add(time.Hour))
	monitor.Sample(context.Background())
	if got := len(alerts.GetActiveAlerts()); got != 2 {
		t.Fatalf("%d open alerts, want both", got)
	}
}

func TestExpiryMonitor_IgnoresWhatDoesNotArchiveAndAnUnreadableSecret(t *testing.T) {
	lab, alerts, _, monitor := expiryLab(t)
	lab.project(t, "deleting", string(domain.StatusDeleting), lab.now.Add(-time.Hour))
	lab.project(t, "building", "PROVISIONING", time.Time{})
	lab.project(t, "stale", "ACTIVE", lab.now.Add(time.Hour))
	monitor.Sample(context.Background())
	open := alerts.GetActiveAlerts()
	if len(open) != 1 || open[0].Metric != "backup.expiry:stale" {
		t.Fatalf("open alerts %+v, want the one stale login", open)
	}
	// A secret that cannot be read this time neither raises nor resolves.
	lab.mock.Secrets = map[string]map[string][]byte{}
	lab.now = lab.now.Add(expiryReadEvery)
	monitor.Sample(context.Background())
	if got := len(alerts.GetActiveAlerts()); got != 1 {
		t.Fatalf("an unreadable secret changed the alerts: %d open", got)
	}
}

func TestExpiryMonitor_ReadsAtMostOncePerInterval(t *testing.T) {
	lab, _, _, monitor := expiryLab(t)
	lab.project(t, "p", "ACTIVE", lab.now.Add(5*time.Hour))
	monitor.Sample(context.Background())
	reads := countSecretReads(lab.mock, "GetSecret:")
	lab.now = lab.now.Add(time.Minute)
	monitor.Sample(context.Background())
	if got := countSecretReads(lab.mock, "GetSecret:"); got != reads {
		t.Fatalf("read the secrets again after a minute: %d -> %d", reads, got)
	}
	lab.now = lab.now.Add(expiryReadEvery)
	monitor.Sample(context.Background())
	if got := countSecretReads(lab.mock, "GetSecret:"); got == reads {
		t.Fatal("never read again")
	}
}

func countSecretReads(mock *k8s.MockClient, prefix string) int {
	n := 0
	for _, call := range mock.Calls {
		if strings.HasPrefix(call, prefix) {
			n++
		}
	}
	return n
}
