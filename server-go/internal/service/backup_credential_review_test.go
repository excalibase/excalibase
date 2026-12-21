package service

import (
	"context"
	"math"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/metrics"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// The runbook deletes the old key when the gauge reads 0, so 0 must mean "every login was looked at and
// none is on an older key": never a pass that skipped or failed projects, never a replica that does not lead.
func TestOlderKeyGaugeIsUnknownWhenAPassCouldNotLookAtEveryLogin(t *testing.T) {
	lab := newRenewalLab(t)
	lab.project(t, "fine", "ACTIVE", lab.now.Add(11*time.Hour))
	lab.project(t, "lost", "ACTIVE", time.Time{}) // its secret cannot be read
	lab.renewer.RenewDue(context.Background())
	if got := metrics.BackupLoginsOnOlderKey(); !math.IsNaN(got) {
		t.Fatalf("gauge %v after a pass with a failed project, want unknown", got)
	}
	lab.project2Secret(t, "lost")
	lab.renewer.RenewDue(context.Background())
	if got := metrics.BackupLoginsOnOlderKey(); got != 0 {
		t.Fatalf("gauge %v after a clean pass, want 0", got)
	}
	lab.renewer.renewIfLeader(context.Background(), fixedLeader{leader: false})
	if got := metrics.BackupLoginsOnOlderKey(); !math.IsNaN(got) {
		t.Fatalf("gauge %v on a replica that does not lead, want unknown", got)
	}
}

type panicLeader struct{}

func (panicLeader) IsLeader(context.Context) (bool, error) { panic("lock session closed under us") }

type panicList struct{ storage.InstanceStore }

func (panicList) FindAll() ([]*domain.DatabaseInstance, error) {
	panic("row with a null the scan cannot take")
}

type panicNotifier struct{}

func (panicNotifier) Notify(context.Context, AlertChange) { panic("mailer nil dereference") }

// Every step of a pass that is not one project's renewal is guarded too: a panic anywhere in the pass
// must not end the process.
func TestRenewalPanicsOutsideAProjectDoNotEndTheProcess(t *testing.T) {
	lab := newRenewalLab(t)
	lab.renewer.renewIfLeader(context.Background(), panicLeader{})

	lab.renewer.cfg.Instances = panicList{lab.store}
	if report := lab.renewer.RenewDue(context.Background()); len(report.Failed) != 1 {
		t.Fatalf("report %+v, want the panicking list reported", report)
	}

	lab = newRenewalLab(t)
	lab.project(t, "lost", "ACTIVE", time.Time{})
	lab.renewer.SetAlerts(NewAlertingService(t.TempDir()), panicNotifier{}, 0)
	lab.renewer.RenewDue(context.Background()) // raises at once and the notifier panics
}

type hangingKube struct {
	k8s.KubeClient
	reads atomic.Int32
}

func (h *hangingKube) GetSecret(ctx context.Context, _, _ string) (map[string][]byte, error) {
	h.reads.Add(1)
	<-ctx.Done()
	return nil, ctx.Err()
}

// One API call that never answers must not hold the shared metrics loop: each read has its own short
// limit and a sample has a total budget.
func TestExpiryMonitor_AHungReadEndsWithinItsLimit(t *testing.T) {
	lab, _, _, monitor := expiryLab(t)
	for _, id := range []string{"a", "b", "c"} {
		lab.project(t, id, "ACTIVE", lab.now.Add(time.Hour))
	}
	kube := &hangingKube{KubeClient: lab.mock}
	monitor.kube = kube
	// The budget outlasts the test: only the per-read limit can end each hung read.
	monitor.readLimit, monitor.sampleBudget = 20*time.Millisecond, time.Minute
	done := make(chan struct{})
	go func() { monitor.Sample(context.Background()); close(done) }()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("the sample is still waiting on a read that never answers")
	}
	if kube.reads.Load() != 3 {
		t.Fatalf("%d reads", kube.reads.Load())
	}
}

// A fleet is read a slice per sample, so thousands of projects never mean thousands of requests at once.
func TestExpiryMonitor_ReadsAFleetInSlices(t *testing.T) {
	lab, alerts, _, monitor := expiryLab(t)
	monitor.readsPerSample = 10
	for i := range 25 {
		lab.project(t, "p"+string(rune('a'+i)), "ACTIVE", lab.now.Add(time.Hour))
	}
	monitor.Sample(context.Background())
	first := countSecretReads(lab.mock, "GetSecret:")
	if first != 10 {
		t.Fatalf("%d reads in the first sample, want 10", first)
	}
	monitor.Sample(context.Background())
	monitor.Sample(context.Background())
	if got := countSecretReads(lab.mock, "GetSecret:"); got != 25 {
		t.Fatalf("%d reads after three samples, want every project once", got)
	}
	if got := len(alerts.GetActiveAlerts()); got != 25 {
		t.Fatalf("%d alerts, want all 25 raised once the cycle has covered them", got)
	}
}

// Rolling this out meets every login minted under the old 12 hour life: all are below the late line until
// the renewer has made its first pass. No project is alerted before that has had time to happen.
func TestExpiryMonitor_WaitsForTheRenewersFirstPassAfterStartup(t *testing.T) {
	lab, alerts, notifier, monitor := expiryLab(t)
	monitor.startupGrace = 30 * time.Minute
	lab.project(t, "old-life", "ACTIVE", lab.now.Add(2*time.Hour))
	monitor.Sample(context.Background())
	if len(alerts.GetActiveAlerts()) != 0 || len(notifier.changes) != 0 {
		t.Fatalf("alerted inside the startup grace: %+v", alerts.GetActiveAlerts())
	}
	lab.now = lab.now.Add(10 * time.Minute)
	lab.renewer.RenewDue(context.Background()) // the renewer's first pass converts it
	lab.now = lab.now.Add(time.Hour)
	monitor.Sample(context.Background())
	if len(alerts.GetActiveAlerts()) != 0 {
		t.Fatalf("a renewed login was alerted: %+v", alerts.GetActiveAlerts())
	}
	lab.project(t, "stuck", "ACTIVE", lab.now.Add(time.Hour))
	lab.now = lab.now.Add(expiryReadEvery)
	monitor.Sample(context.Background())
	if got := alerts.GetActiveAlerts(); len(got) != 1 || !strings.HasSuffix(got[0].Metric, ":stuck") {
		t.Fatalf("after the grace the unrenewed login must alert: %+v", got)
	}
}
