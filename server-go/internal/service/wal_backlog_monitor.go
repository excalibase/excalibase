package service

import (
	"context"
	"fmt"
	"log"
	"maps"
	"strings"
	"sync"
	"time"

	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

const (
	walBacklogMetricPrefix = "wal.backlog:"
	// walReadyMetric is CloudNativePG's count of WAL files waiting for upload.
	walReadyMetric = `cnpg_collector_pg_wal_archive_status{value="ready"}`
	// walSegmentBytes is the size of one WAL file (the Postgres default; the platform never changes it).
	walSegmentBytes = 16 << 20
	// walBacklogShare is the part of the disk the waiting WAL may take before the
	// alert: with uploads stuck a 5Gi disk filled in under 3 minutes (EXC-1046), and
	// a healthy upload left 3 files waiting at most under the heaviest write load
	// measured, so 10% (32 files on 5Gi) is ten times the healthy figure and still
	// leaves the other 90% of the disk to act in.
	walBacklogShare = 10
	// walBacklogFloorFiles keeps a small disk's limit far from the healthy 3.
	walBacklogFloorFiles = 20
	// walBacklogReaders bounds the exporter reads in flight.
	walBacklogReaders = 8
	walReadTimeout    = 10 * time.Second
)

// ExporterExec runs a command in a database pod; a Kubernetes client has it.
type ExporterExec interface {
	ExecInPod(ctx context.Context, namespace, pod, container string, cmd []string) (string, error)
}

// walBacklogLimits are the number of waiting WAL files at which the alert is
// raised and under which it is closed (half, so an upload that flaps around
// the limit stays one outage). The limit follows the disk: the same file count
// is a bigger share of a small disk.
func walBacklogLimits(disk string) (raise, lowMark int, err error) {
	size, err := resource.ParseQuantity(disk)
	if err != nil || size.Value() <= 0 {
		return 0, 0, fmt.Errorf("disk size %q cannot be read", disk)
	}
	raise = max(int(size.Value()*walBacklogShare/100/walSegmentBytes), walBacklogFloorFiles)
	return raise, raise / 2, nil
}

// WALBacklogMonitor raises a platform alert when a database has more WAL files
// waiting for upload than its disk can spare (EXC-1046). The archive check of
// WALArchiveMonitor reads only whether CloudNativePG calls archiving failed:
// an upload that is slow rather than failing leaves it True while the files
// pile up (265 files, disk 95%, in 4 minutes), and every flip back to True
// restarts its clock. This one counts the files, so it never depends on that
// condition. The count is read from the primary's exporter, the way the metrics
// read does; a read that fails neither raises nor closes an alert.
type WALBacklogMonitor struct {
	clusters   ClusterLister
	namespaces ClusterNamespaces
	exec       ExporterExec
	alerts     *AlertingService
	now        func() time.Time
	notifier   AlertNotifier
	// customer tells the project's own owners (EXC-1060); nil tells nobody.
	customer *customerLink
}

// SetCustomerNotices tells each project's owners while files pile up, and when they have drained.
func (m *WALBacklogMonitor) SetCustomerNotices(notices CustomerUploads, projects ProjectsByNamespace) {
	m.customer = &customerLink{notices: notices, projects: projects}
}

func NewWALBacklogMonitor(clusters ClusterLister, namespaces ClusterNamespaces, exec ExporterExec, alerts *AlertingService, now func() time.Time) *WALBacklogMonitor {
	return &WALBacklogMonitor{clusters: clusters, namespaces: namespaces, exec: exec, alerts: alerts, now: now}
}

// SetNotifier sends every raised or resolved alert on; without one it is only recorded.
func (m *WALBacklogMonitor) SetNotifier(notifier AlertNotifier) { m.notifier = notifier }

type backlogReading struct {
	metric         string
	namespace      string
	cluster        string
	raise, lowMark int
	waiting        int
	readSucceeded  bool
}

// Sample checks once.
func (m *WALBacklogMonitor) Sample(ctx context.Context) {
	namespaces, err := m.namespaces(ctx)
	if err != nil {
		log.Printf("ERROR: wal backlog monitor: list project namespaces: %v", err)
		return
	}
	var targets []*backlogReading
	unreadable := map[string]bool{}
	seen := map[string]bool{}
	for _, namespace := range namespaces {
		listed, err := m.list(ctx, namespace)
		if err != nil {
			log.Printf("ERROR: wal backlog monitor: list clusters in %s: %v", namespace, err)
			unreadable[namespace] = true
			continue
		}
		for _, cluster := range listed {
			seen[walBacklogMetricPrefix+cluster.GetNamespace()+"/"+cluster.GetName()] = true
			if target := backlogTarget(cluster); target != nil {
				targets = append(targets, target)
			}
		}
	}
	m.readAll(ctx, targets)
	now := m.now()
	// keep holds the namespaces whose project warning stands: breached, or not readable this time.
	keep := maps.Clone(unreadable)
	for _, target := range targets {
		if target.readSucceeded {
			if m.track(ctx, target, now) {
				keep[target.namespace] = true
			}
		} else {
			keep[target.namespace] = true
		}
	}
	m.resolveGone(ctx, seen, unreadable)
	m.customer.reconcile(ctx, UploadsWaiting, keep)
}

// backlogTarget is what to read for a cluster, or nil for one with no running
// primary to ask or no disk size to judge by.
func backlogTarget(cluster *unstructured.Unstructured) *backlogReading {
	if k8s.ClusterHibernated(cluster) {
		return nil
	}
	primary, _, _ := unstructured.NestedString(cluster.Object, cnpgStatusField, currentPrimaryField)
	if primary == "" {
		return nil
	}
	disk, _, _ := unstructured.NestedString(cluster.Object, "spec", "storage", "size")
	raise, lowMark, err := walBacklogLimits(disk)
	if err != nil {
		log.Printf("ERROR: wal backlog monitor: cluster %s/%s: %v", cluster.GetNamespace(), cluster.GetName(), err)
		return nil
	}
	return &backlogReading{
		metric: walBacklogMetricPrefix + cluster.GetNamespace() + "/" + cluster.GetName(), namespace: cluster.GetNamespace(),
		cluster: primary, raise: raise, lowMark: lowMark,
	}
}

func (m *WALBacklogMonitor) list(ctx context.Context, namespace string) ([]*unstructured.Unstructured, error) {
	ctx, cancel := context.WithTimeout(ctx, walListTimeout)
	defer cancel()
	return m.clusters.ListCRDs(ctx, k8s.CNPGClusterGVR, namespace)
}

// readAll asks every primary, a few at a time, so a slow pod does not hold up the rest.
func (m *WALBacklogMonitor) readAll(ctx context.Context, targets []*backlogReading) {
	slots := make(chan struct{}, walBacklogReaders)
	var wg sync.WaitGroup
	for _, target := range targets {
		wg.Add(1)
		slots <- struct{}{}
		go func() {
			defer wg.Done()
			defer func() { <-slots }()
			readCtx, cancel := context.WithTimeout(ctx, walReadTimeout)
			defer cancel()
			target.waiting, target.readSucceeded = m.readWaiting(readCtx, target)
		}()
	}
	wg.Wait()
}

func (m *WALBacklogMonitor) readWaiting(ctx context.Context, target *backlogReading) (int, bool) {
	response, err := m.exec.ExecInPod(ctx, target.namespace, target.cluster, postgresContainer, []string{"bash", "-c", exporterRequest})
	if err != nil {
		log.Printf("wal backlog monitor: read %s/%s: %v", target.namespace, target.cluster, err)
		return 0, false
	}
	body, err := exporterBody(response)
	if err != nil {
		log.Printf("wal backlog monitor: read %s/%s: %v", target.namespace, target.cluster, err)
		return 0, false
	}
	waiting, ok := parseLabeledMetrics(body)[walReadyMetric]
	return int(waiting), ok
}

// track raises or closes the platform alert and reports whether the database is over its limit.
func (m *WALBacklogMonitor) track(ctx context.Context, target *backlogReading, now time.Time) bool {
	breached := target.waiting >= target.raise || (m.isOpen(target.metric) && target.waiting >= target.lowMark)
	change := m.alerts.Track("", target.metric, breached, func() domain.Alert {
		return domain.Alert{
			ID:       fmt.Sprintf("wal.backlog-%s-%d", strings.ReplaceAll(strings.TrimPrefix(target.metric, walBacklogMetricPrefix), "/", "-"), now.UnixNano()),
			Severity: alertSeverityCritical,
			Message: fmt.Sprintf("Database %s has %d WAL files (%d MB) waiting for upload, more than %d allowed for its disk; the waiting WAL fills the disk, and a full disk stops the database. Check the upload speed, the backup credential and the object store",
				strings.TrimPrefix(target.metric, walBacklogMetricPrefix), target.waiting, target.waiting*walSegmentBytes>>20, target.raise),
			Timestamp: &domain.FlexTime{Time: now},
		}
	})
	if m.notifier != nil && (change.Raised != nil || change.Resolved != nil) {
		m.notifier.Notify(ctx, change)
	}
	if breached {
		m.customer.tell(ctx, target.namespace, UploadsWaiting, true)
	}
	return breached
}

func (m *WALBacklogMonitor) isOpen(metric string) bool {
	for _, open := range m.alerts.GetActiveAlerts() {
		if open.ProjectID == "" && open.Metric == metric {
			return true
		}
	}
	return false
}

// resolveGone closes the alert of a cluster that no longer exists. One whose
// namespace could not be listed, or that is still there but could not be read
// this time, is left as it is.
func (m *WALBacklogMonitor) resolveGone(ctx context.Context, seen, unreadable map[string]bool) {
	for _, open := range m.alerts.GetActiveAlerts() {
		if open.ProjectID != "" || !strings.HasPrefix(open.Metric, walBacklogMetricPrefix) || seen[open.Metric] {
			continue
		}
		namespace, _, _ := strings.Cut(strings.TrimPrefix(open.Metric, walBacklogMetricPrefix), "/")
		if unreadable[namespace] {
			continue
		}
		change := m.alerts.Track("", open.Metric, false, nil)
		if m.notifier != nil && change.Resolved != nil {
			m.notifier.Notify(ctx, change)
		}
	}
}
