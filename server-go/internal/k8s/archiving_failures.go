package k8s

import (
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// ArchivingFailure is a cluster whose CloudNativePG ContinuousArchiving
// condition is False: the last WAL upload failed and none has succeeded since.
type ArchivingFailure struct {
	Namespace string
	Cluster   string
	// Since is when the condition turned False; zero when the cluster's time
	// cannot be read.
	Since   time.Time
	Message string
}

// ArchivingFailures picks the clusters that are failing to archive. A paused
// (hibernated) cluster is skipped: it runs nothing, so nothing is left
// unarchived (EXC-758 leaves a paused project's last backup valid). A database
// asleep in the warm pool is not: it sleeps most of the time, and its condition
// is the last one its instance wrote, so a failure from before the sleep or from
// its shutdown stays visible (EXC-994); the caller leaves out one whose owner
// paused it (WALArchiveMonitor.SetPausedNamespaces).
func ArchivingFailures(clusters []*unstructured.Unstructured) []ArchivingFailure {
	var failures []ArchivingFailure
	for _, cluster := range clusters {
		if cluster == nil || (ClusterHibernated(cluster) && !ClusterWarmFenced(cluster)) {
			continue
		}
		if failure, failing := archivingFailureOf(cluster); failing {
			failures = append(failures, failure)
		}
	}
	return failures
}

func archivingFailureOf(cluster *unstructured.Unstructured) (ArchivingFailure, bool) {
	conditions, _, _ := unstructured.NestedSlice(cluster.Object, "status", "conditions")
	for _, entry := range conditions {
		condition, ok := entry.(map[string]interface{})
		if !ok || condition["type"] != "ContinuousArchiving" || condition["status"] != "False" {
			continue
		}
		failure := ArchivingFailure{Namespace: cluster.GetNamespace(), Cluster: cluster.GetName()}
		failure.Message, _ = condition["message"].(string)
		failure.Since = conditionTime(condition)
		return failure, true
	}
	return ArchivingFailure{}, false
}

// conditionTime is when the condition last changed, zero when it cannot be read.
func conditionTime(condition map[string]interface{}) time.Time {
	stamp, _ := condition["lastTransitionTime"].(string)
	parsed, err := time.Parse(time.RFC3339, stamp)
	if err != nil {
		return time.Time{}
	}
	return parsed
}
