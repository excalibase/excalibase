package service

import (
	"context"
	"fmt"
	"log"
	"maps"
	"slices"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

const (
	walArchiveMetricPrefix = "wal.archiving:"
	walMonitorMetricPrefix = "wal.monitor:"
	// walMonitorProject names the one failure the monitor raises about itself.
	walMonitorProject = "clusters"
	// walListTimeout bounds one namespace's cluster list.
	walListTimeout = 10 * time.Second
)

// ClusterLister reads custom resources; a Kubernetes client has it.
type ClusterLister interface {
	ListCRDs(ctx context.Context, gvr schema.GroupVersionResource, namespace string) ([]*unstructured.Unstructured, error)
}

// ClusterNamespaces are the namespaces whose database clusters the monitor reads.
type ClusterNamespaces func(ctx context.Context) ([]string, error)

// ProjectNamespaces lists the namespaces of the Kubernetes Postgres projects in
// store that have a cluster to read: not one being built, failed or torn down,
// whose namespace may be gone and whose list would be refused. Provisioning may read clusters in a project's namespace and nowhere
// else, so the monitor asks per namespace and never across all of them.
func ProjectNamespaces(store storage.InstanceStore) ClusterNamespaces {
	return func(context.Context) ([]string, error) {
		instances, err := store.FindAll()
		if err != nil {
			return nil, fmt.Errorf("list projects: %w", err)
		}
		seen := map[string]bool{}
		var namespaces []string
		for _, inst := range instances {
			if hasCluster(inst) && inst.DeploymentMode != domain.ModeDocker && !seen[inst.Namespace] {
				seen[inst.Namespace] = true
				namespaces = append(namespaces, inst.Namespace)
			}
		}
		return namespaces, nil
	}
}

// WALArchiveMonitor raises a platform alert when a database cluster has been
// failing to archive its WAL for longer than a threshold (EXC-784). Uploads
// failed for ten days in EXC-773 and the unarchived WAL filled two disks while
// nothing told anyone. It reads CloudNativePG's own ContinuousArchiving
// condition, so it also catches a renewer that hung instead of failing, and it
// runs on the metrics loop beside the pod pressure checks (EXC-747): the
// platform has no Prometheus (EXC-633). The alert is a platform alert with no
// project, mailed to the platform admins. A monitor that cannot read the
// clusters raises its own alert, so it cannot fail silently.
type WALArchiveMonitor struct {
	clusters   ClusterLister
	namespaces ClusterNamespaces
	alerts     *AlertingService
	after      time.Duration
	now        func() time.Time
	notifier   AlertNotifier
	self       *failureAlerts
	// listTimeout bounds each namespace's list, so a slow API server cannot stall the tick.
	listTimeout time.Duration
	// firstSeen ages a condition whose own time cannot be read.
	firstSeen map[string]time.Time
	// paused names the namespaces of projects their owner paused; nil reads none.
	paused func(ctx context.Context) (map[string]bool, error)
	// customer tells the failing project's own owners (EXC-1060); nil tells nobody.
	customer *customerLink
}

// SetCustomerNotices tells each project's owners, at the same threshold as the platform's admins,
// that its uploads fail and when they work again.
func (m *WALArchiveMonitor) SetCustomerNotices(notices CustomerUploads, projects ProjectsByNamespace) {
	m.customer = &customerLink{notices: notices, projects: projects}
}

func NewWALArchiveMonitor(clusters ClusterLister, namespaces ClusterNamespaces, alerts *AlertingService, after time.Duration, now func() time.Time) *WALArchiveMonitor {
	m := &WALArchiveMonitor{clusters: clusters, namespaces: namespaces, alerts: alerts, after: after, now: now, firstSeen: map[string]time.Time{}, listTimeout: walListTimeout}
	m.self = newFailureAlerts(alerts, nil, after, walMonitorMetricPrefix, describeMonitorFailure)
	return m
}

// SetNotifier sends every raised or resolved alert on; without one it is only recorded.
func (m *WALArchiveMonitor) SetNotifier(notifier AlertNotifier) {
	m.notifier = notifier
	m.self.notifier = notifier
}

func describeMonitorFailure(_ string, failing time.Duration, cause error) string {
	return fmt.Sprintf("The WAL archive check cannot read the database clusters (%v) and has not for %s, so a database that cannot archive would go unnoticed. Check provisioning's access to the clusters resource in the project namespaces",
		cause, failing)
}

// SetPausedNamespaces names the namespaces of paused projects. A hibernated
// database asleep in the warm pool there is quiet, the same as an always-on
// paused cluster; one asleep in an active project still reports (EXC-994).
func (m *WALArchiveMonitor) SetPausedNamespaces(paused func(ctx context.Context) (map[string]bool, error)) {
	m.paused = paused
}

// Sample checks once. A namespace that cannot be read raises and resolves
// nothing for its clusters, and a read that keeps failing is its own alert.
func (m *WALArchiveMonitor) Sample(ctx context.Context) {
	now := m.now()
	namespaces, err := m.namespaces(ctx)
	if err != nil {
		log.Printf("ERROR: wal archive monitor: list project namespaces: %v", err)
		m.self.track(ctx, now, map[string]error{walMonitorProject: err}, nil)
		return
	}
	var clusters []*unstructured.Unstructured
	unreadable := map[string]bool{}
	var firstFailure error
	for _, namespace := range namespaces {
		listed, err := m.list(ctx, namespace)
		if err != nil {
			log.Printf("ERROR: wal archive monitor: list clusters in %s: %v", namespace, err)
			unreadable[namespace] = true
			if firstFailure == nil {
				firstFailure = fmt.Errorf("namespace %s: %w", namespace, err)
			}
			continue
		}
		clusters = append(clusters, listed...)
	}
	if firstFailure != nil {
		m.self.track(ctx, now, map[string]error{walMonitorProject: firstFailure}, nil)
	} else {
		m.self.track(ctx, now, nil, []string{walMonitorProject})
	}
	failing := map[string]bool{}
	// keep holds the namespaces whose project warning stands: still failing, or not readable this time.
	keep := maps.Clone(unreadable)
	for _, failure := range k8s.ArchivingFailures(m.withoutOwnerPaused(ctx, clusters)) {
		metric := walArchiveMetricPrefix + failure.Namespace + "/" + failure.Cluster
		failing[metric] = true
		since := m.since(metric, failure, now)
		breached := m.isOpen(metric) || now.Sub(since) >= m.after
		change := m.alerts.Track("", metric, breached, func() domain.Alert {
			return m.alertFor(failure, now.Sub(since), now)
		})
		m.notify(ctx, change)
		if breached {
			m.customer.tell(ctx, failure.Namespace, UploadsFailing, true)
			keep[failure.Namespace] = true
		}
	}
	m.resolveRecovered(ctx, failing, unreadable)
	m.customer.reconcile(ctx, UploadsFailing, keep)
}

func (m *WALArchiveMonitor) list(ctx context.Context, namespace string) ([]*unstructured.Unstructured, error) {
	ctx, cancel := context.WithTimeout(ctx, m.listTimeout)
	defer cancel()
	return m.clusters.ListCRDs(ctx, k8s.CNPGClusterGVR, namespace)
}

func (m *WALArchiveMonitor) isOpen(metric string) bool {
	for _, open := range m.alerts.GetActiveAlerts() {
		if open.ProjectID == "" && open.Metric == metric {
			return true
		}
	}
	return false
}

func (m *WALArchiveMonitor) since(metric string, failure k8s.ArchivingFailure, now time.Time) time.Time {
	if !failure.Since.IsZero() {
		return failure.Since
	}
	if seen, ok := m.firstSeen[metric]; ok {
		return seen
	}
	m.firstSeen[metric] = now
	return now
}

// resolveRecovered closes the alert of a cluster that archives again, was
// hibernated, or is gone. The alerts of a namespace that could not be read are
// left as they are.
func (m *WALArchiveMonitor) resolveRecovered(ctx context.Context, failing, unreadable map[string]bool) {
	for metric := range m.firstSeen {
		if !failing[metric] {
			delete(m.firstSeen, metric)
		}
	}
	for _, open := range m.alerts.GetActiveAlerts() {
		if open.ProjectID != "" || !strings.HasPrefix(open.Metric, walArchiveMetricPrefix) || failing[open.Metric] {
			continue
		}
		namespace, _, _ := strings.Cut(strings.TrimPrefix(open.Metric, walArchiveMetricPrefix), "/")
		if !unreadable[namespace] {
			m.notify(ctx, m.alerts.Track("", open.Metric, false, nil))
		}
	}
}

func (m *WALArchiveMonitor) alertFor(failure k8s.ArchivingFailure, failing time.Duration, now time.Time) domain.Alert {
	return domain.Alert{
		ID:       fmt.Sprintf("wal.archiving-%s-%s-%d", failure.Namespace, failure.Cluster, now.UnixNano()),
		Severity: "CRITICAL",
		Message: fmt.Sprintf("Database %s in namespace %s has failed to archive WAL for %s; the unarchived WAL fills its disk and point-in-time recovery stops at the last upload. Check its backup credential and the object store",
			failure.Cluster, failure.Namespace, failing.Round(time.Minute)),
		Timestamp: &domain.FlexTime{Time: now},
	}
}

func (m *WALArchiveMonitor) notify(ctx context.Context, change AlertChange) {
	if m.notifier != nil && (change.Raised != nil || change.Resolved != nil) {
		m.notifier.Notify(ctx, change)
	}
}

// ActiveProjectIDs lists the projects whose stored status is ACTIVE. The warm
// pool acts on no other: a paused or deleted project is its owner's (EXC-994).
func ActiveProjectIDs(store storage.InstanceStore) func(context.Context) (map[string]bool, error) {
	return func(context.Context) (map[string]bool, error) {
		instances, err := store.FindAll()
		if err != nil {
			return nil, fmt.Errorf("list projects: %w", err)
		}
		active := map[string]bool{}
		for _, inst := range instances {
			if inst.Status == string(domain.StatusActive) {
				active[inst.ProjectID] = true
			}
		}
		return active, nil
	}
}

// ProjectActive reports whether one project's stored status is ACTIVE; a
// project not found is not. The warm pool asks it under the disk's lease, so a
// pause recorded after its pass listed the project still wins (EXC-994).
func ProjectActive(store storage.InstanceStore) func(context.Context, string) (bool, error) {
	return func(_ context.Context, projectID string) (bool, error) {
		inst, err := store.FindByProjectID(projectID)
		if err != nil {
			return false, fmt.Errorf(readProjectFailed, projectID, err)
		}
		return inst != nil && inst.Status == string(domain.StatusActive), nil
	}
}

// withoutOwnerPaused leaves out the hibernated pool databases of paused projects.
// The paused list is read only when such a database is there; a list that
// cannot be read leaves every cluster in, so nothing is hidden.
func (m *WALArchiveMonitor) withoutOwnerPaused(ctx context.Context, clusters []*unstructured.Unstructured) []*unstructured.Unstructured {
	pooledCold := func(cluster *unstructured.Unstructured) bool {
		return cluster != nil && k8s.ClusterHibernated(cluster) && k8s.ClusterWarmFenced(cluster)
	}
	if m.paused == nil || !slices.ContainsFunc(clusters, pooledCold) {
		return clusters
	}
	paused, err := m.paused(ctx)
	if err != nil {
		log.Printf("ERROR: wal archive monitor: list paused projects: %v", err)
		return clusters
	}
	return slices.DeleteFunc(slices.Clone(clusters), func(cluster *unstructured.Unstructured) bool {
		return pooledCold(cluster) && paused[cluster.GetNamespace()]
	})
}

// PausedNamespaces lists the namespaces of projects their owner paused or is pausing.
func PausedNamespaces(store storage.InstanceStore) func(context.Context) (map[string]bool, error) {
	return func(context.Context) (map[string]bool, error) {
		instances, err := store.FindAll()
		if err != nil {
			return nil, fmt.Errorf("list projects: %w", err)
		}
		paused := map[string]bool{}
		for _, inst := range instances {
			if inst.Status == string(domain.StatusPausing) || inst.Status == string(domain.StatusPaused) {
				paused[inst.Namespace] = true
			}
		}
		return paused, nil
	}
}
