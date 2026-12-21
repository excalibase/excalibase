package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

type fakeExporterExec struct {
	mu     sync.Mutex
	ready  map[string]int // pod -> files waiting
	err    map[string]error
	status string // HTTP status line, "" = 200
	asked  []string
}

func (f *fakeExporterExec) ExecInPod(_ context.Context, namespace, pod, container string, cmd []string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.asked = append(f.asked, namespace+"/"+pod+"/"+container)
	if err := f.err[pod]; err != nil {
		return "", err
	}
	status := f.status
	if status == "" {
		status = "200 OK"
	}
	body := fmt.Sprintf("cnpg_backends_total{state=\"idle\"} 1\ncnpg_collector_pg_wal_archive_status{value=\"ready\"} %d\ncnpg_collector_pg_wal_archive_status{value=\"done\"} 7\n", f.ready[pod])
	return "HTTP/1.0 " + status + "\r\n\r\n" + body, nil
}

func backlogCluster(name, disk string) *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]interface{}{
		"metadata": map[string]interface{}{"name": name, "namespace": "ns-" + name},
		"spec":     map[string]interface{}{"storage": map[string]interface{}{"size": disk}},
		"status":   map[string]interface{}{"currentPrimary": name + "-1"},
	}}
}

func newBacklogMonitor(t *testing.T, l *fakeClusterLister, exec *fakeExporterExec, namespaces []string) (*WALBacklogMonitor, *AlertingService, *walNotifier) {
	t.Helper()
	alerts := NewAlertingService(t.TempDir())
	notifier := &walNotifier{}
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	monitor := NewWALBacklogMonitor(l, func(context.Context) ([]string, error) { return namespaces, nil }, exec, alerts, func() time.Time { return now })
	monitor.SetNotifier(notifier)
	return monitor, alerts, notifier
}

// The threshold is 10% of the disk: 32 segments of 16 MiB on 5Gi. Healthy
// uploads kept 3 waiting at most under full write load (EXC-1046, run4).
func TestWALBacklogLimit(t *testing.T) {
	cases := []struct {
		disk       string
		raise, low int
	}{
		{"5Gi", 32, 16},
		{"50Gi", 320, 160},
		{"500Gi", 3200, 1600},
		{"1Gi", 20, 10}, // the floor: far above the 3 a healthy upload leaves
	}
	for _, tc := range cases {
		t.Run(tc.disk, func(t *testing.T) {
			raise, lowMark, err := walBacklogLimits(tc.disk)
			if err != nil {
				t.Fatal(err)
			}
			if raise != tc.raise || lowMark != tc.low {
				t.Errorf("limits = %d/%d, want %d/%d", raise, lowMark, tc.raise, tc.low)
			}
		})
	}
	if _, _, err := walBacklogLimits("lots"); err == nil {
		t.Error("an unreadable disk size gave a limit")
	}
}

// A slow upload: 265 files waiting while ContinuousArchiving stayed True (run5).
// The monitor never reads that condition, so a flip back to True changes nothing.
func TestWALBacklogMonitor_RaisesOnceWhileTheConditionSaysTrue(t *testing.T) {
	cluster := backlogCluster("p1", "5Gi")
	cluster.Object["status"].(map[string]interface{})["conditions"] = []interface{}{
		map[string]interface{}{"type": "ContinuousArchiving", "status": "True"},
	}
	exec := &fakeExporterExec{ready: map[string]int{"p1-1": 265}}
	monitor, alerts, notifier := newBacklogMonitor(t, lister(cluster), exec, []string{"ns-p1"})

	monitor.Sample(context.Background())
	monitor.Sample(context.Background())

	if got := openMetrics(alerts); len(got) != 1 || got[0] != "wal.backlog:ns-p1/p1" {
		t.Fatalf("open alerts = %v", got)
	}
	raised := 0
	for _, change := range notifier.changes {
		if change.Raised != nil {
			raised++
			if change.Raised.Severity != "CRITICAL" || !strings.Contains(change.Raised.Message, "265") {
				t.Errorf("alert = %+v", change.Raised)
			}
		}
	}
	if raised != 1 {
		t.Errorf("raised %d times, want once", raised)
	}
	if len(exec.asked) == 0 || exec.asked[0] != "ns-p1/p1-1/postgres" {
		t.Errorf("exec went to %v, want the primary's postgres container", exec.asked)
	}
}

func TestWALBacklogMonitor_StaysQuietBelowTheLimit(t *testing.T) {
	exec := &fakeExporterExec{ready: map[string]int{"p1-1": 31}}
	monitor, alerts, notifier := newBacklogMonitor(t, lister(backlogCluster("p1", "5Gi")), exec, []string{"ns-p1"})
	monitor.Sample(context.Background())
	if len(openMetrics(alerts)) != 0 || len(notifier.changes) != 0 {
		t.Errorf("31 waiting on 5Gi raised %v", openMetrics(alerts))
	}
}

// A backlog that dips under the raise level but is still large is the same
// outage: it stays open until it is under half the level, so a flapping
// upload does not close and reopen it.
func TestWALBacklogMonitor_ResolvesOnlyUnderHalfTheLimit(t *testing.T) {
	exec := &fakeExporterExec{ready: map[string]int{"p1-1": 100}}
	monitor, alerts, notifier := newBacklogMonitor(t, lister(backlogCluster("p1", "5Gi")), exec, []string{"ns-p1"})
	monitor.Sample(context.Background())
	for _, waiting := range []int{31, 17} {
		exec.ready["p1-1"] = waiting
		monitor.Sample(context.Background())
		if len(openMetrics(alerts)) != 1 {
			t.Fatalf("%d waiting closed the alert too early", waiting)
		}
	}
	exec.ready["p1-1"] = 15
	monitor.Sample(context.Background())
	if len(openMetrics(alerts)) != 0 {
		t.Fatal("15 waiting did not close the alert")
	}
	resolved := 0
	for _, change := range notifier.changes {
		if change.Resolved != nil {
			resolved++
		}
	}
	if resolved != 1 {
		t.Errorf("resolved %d times, want once", resolved)
	}
	// Control: falling back over the level raises a fresh alert.
	exec.ready["p1-1"] = 40
	monitor.Sample(context.Background())
	if len(openMetrics(alerts)) != 1 {
		t.Error("a new backlog did not raise again")
	}
}

// A read that fails says nothing: it neither raises nor resolves.
func TestWALBacklogMonitor_AnUnreadableDatabaseChangesNothing(t *testing.T) {
	exec := &fakeExporterExec{ready: map[string]int{"p1-1": 100}}
	monitor, alerts, _ := newBacklogMonitor(t, lister(backlogCluster("p1", "5Gi")), exec, []string{"ns-p1"})
	monitor.Sample(context.Background())
	exec.err = map[string]error{"p1-1": errors.New("pod is not running")}
	monitor.Sample(context.Background())
	if len(openMetrics(alerts)) != 1 {
		t.Fatal("a failed read closed an open alert")
	}
	exec.err = nil
	exec.ready["p1-1"] = 0
	exec.status = "503 Service Unavailable"
	monitor.Sample(context.Background())
	if len(openMetrics(alerts)) != 1 {
		t.Fatal("an exporter that answered 503 closed an open alert")
	}
	// Control: the same database read normally does close it.
	exec.status = ""
	monitor.Sample(context.Background())
	if len(openMetrics(alerts)) != 0 {
		t.Fatal("a normal read of 0 waiting did not close the alert")
	}
}

func TestWALBacklogMonitor_SkipsWhatItCannotRead(t *testing.T) {
	hibernated := backlogCluster("p1", "5Gi")
	hibernated.SetAnnotations(map[string]string{"cnpg.io/hibernation": "on"})
	noPrimary := backlogCluster("p2", "5Gi")
	delete(noPrimary.Object["status"].(map[string]interface{}), "currentPrimary")
	badDisk := backlogCluster("p3", "lots")
	exec := &fakeExporterExec{ready: map[string]int{"p1-1": 500, "p2-1": 500, "p3-1": 500}}
	monitor, alerts, _ := newBacklogMonitor(t, lister(hibernated, noPrimary, badDisk), exec, []string{"ns-p1", "ns-p2", "ns-p3"})
	monitor.Sample(context.Background())
	if len(openMetrics(alerts)) != 0 || len(exec.asked) > 1 {
		t.Errorf("alerts %v, exec calls %v", openMetrics(alerts), exec.asked)
	}
}

func TestWALBacklogMonitor_ResolvesTheAlertOfAGoneCluster(t *testing.T) {
	l := lister(backlogCluster("p1", "5Gi"))
	exec := &fakeExporterExec{ready: map[string]int{"p1-1": 100}}
	monitor, alerts, _ := newBacklogMonitor(t, l, exec, []string{"ns-p1"})
	monitor.Sample(context.Background())
	l.byNamespace["ns-p1"] = nil
	monitor.Sample(context.Background())
	if len(openMetrics(alerts)) != 0 {
		t.Error("the alert of a deleted cluster stayed open")
	}
	// Control: a namespace that cannot be listed leaves the alert alone.
	l.byNamespace["ns-p1"] = []*unstructured.Unstructured{backlogCluster("p1", "5Gi")}
	monitor.Sample(context.Background())
	l.errs["ns-p1"] = clusterListForbidden()
	monitor.Sample(context.Background())
	if len(openMetrics(alerts)) != 1 {
		t.Error("an unreadable namespace closed an open alert")
	}
}

func TestWALBacklogMonitor_OneAlertPerClusterAcrossNamespaces(t *testing.T) {
	exec := &fakeExporterExec{ready: map[string]int{"p1-1": 100, "p2-1": 3}}
	monitor, alerts, _ := newBacklogMonitor(t, lister(backlogCluster("p1", "5Gi"), backlogCluster("p2", "5Gi")), exec, []string{"ns-p1", "ns-p2"})
	monitor.Sample(context.Background())
	if got := openMetrics(alerts); len(got) != 1 || got[0] != "wal.backlog:ns-p1/p1" {
		t.Errorf("open alerts = %v, want only p1", got)
	}
}
