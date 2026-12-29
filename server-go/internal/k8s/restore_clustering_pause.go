package k8s

import (
	"strconv"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// MOCO makes its primary writable again on its own, so a MySQL database is
// held read-only with clustering stopped, as MOCO documents for it
// (docs/usage.md, "Set to Read Only"). The restore notes its stop, and
// whether clustering was stopped by someone else already (EXC-1219).
const (
	restoreStoppedWrites = "excalibase.io/restore-writes-stopped"
	// An only copy is held offline; the value is its event scheduler before.
	restoreOffline         = "excalibase.io/restore-offline"
	restoreReopening       = "excalibase.io/restore-reopening"
	clusteringWasRunning   = "resume-clustering"
	clusteringWasStopped   = "keep-clustering-stopped"
	mocoClusteringActive   = "ClusteringActive"
	mocoConditionFalse     = "False"
	mocoConditionsField    = "conditions"
	mocoConditionTypeField = "type"
)

// WithClusteringStopped is a copy of the MySQLCluster whose clustering is
// stopped for a restore.
func WithClusteringStopped(cluster *unstructured.Unstructured) *unstructured.Unstructured {
	changed := cluster.DeepCopy()
	annotations := changed.GetAnnotations()
	if annotations == nil {
		annotations = map[string]string{}
	}
	if annotations[restoreStoppedWrites] == "" {
		annotations[restoreStoppedWrites] = clusteringWasRunning
		if annotations[mocoClusteringStopped] != "" {
			annotations[restoreStoppedWrites] = clusteringWasStopped
		}
	}
	annotations[mocoClusteringStopped] = "true"
	// Closed anew: an opening begun before this no longer counts.
	delete(annotations, restoreReopening)
	changed.SetAnnotations(annotations)
	return changed
}

// WithOfflineNoted is a copy of the cluster noting that a restore takes its
// database offline, and how its event scheduler was. The first note stands.
func WithOfflineNoted(cluster *unstructured.Unstructured, events string) *unstructured.Unstructured {
	changed := cluster.DeepCopy()
	annotations := changed.GetAnnotations()
	if annotations == nil {
		annotations = map[string]string{}
	}
	if annotations[restoreOffline] == "" {
		annotations[restoreOffline] = events
	}
	changed.SetAnnotations(annotations)
	return changed
}

// WithWritesReopening is a copy of the cluster noting that its database is about to take writes again. mark
// makes every note a new one, so the API server versions the object for it.
func WithWritesReopening(cluster *unstructured.Unstructured, mark string) *unstructured.Unstructured {
	changed := cluster.DeepCopy()
	annotations := changed.GetAnnotations()
	if annotations == nil {
		annotations = map[string]string{}
	}
	annotations[restoreReopening] = mark
	changed.SetAnnotations(annotations)
	return changed
}

// WritesReopening says an opening was begun and the database not closed again since.
func WritesReopening(cluster *unstructured.Unstructured) bool {
	return cluster.GetAnnotations()[restoreReopening] != ""
}

// OpeningSince says an opening was begun after t: its mark is the time it began.
func OpeningSince(cluster *unstructured.Unstructured, t time.Time) bool {
	began, err := strconv.ParseInt(cluster.GetAnnotations()[restoreReopening], 36, 64)
	return err == nil && time.Unix(0, began).After(t)
}

// OfflineNoted says a restore noted that it took the database offline.
func OfflineNoted(cluster *unstructured.Unstructured) (string, bool) {
	events := cluster.GetAnnotations()[restoreOffline]
	return events, events != ""
}

// RestoreStoppedWrites says a restore noted a stop on the cluster.
func RestoreStoppedWrites(cluster *unstructured.Unstructured) bool {
	return cluster.GetAnnotations()[restoreStoppedWrites] != ""
}

// WithoutClusteringStop is a copy of the cluster without the restore's note,
// its clustering as the restore found it; false when there is no note.
func WithoutClusteringStop(cluster *unstructured.Unstructured) (*unstructured.Unstructured, bool) {
	if !RestoreStoppedWrites(cluster) {
		return cluster, false
	}
	changed := cluster.DeepCopy()
	annotations := changed.GetAnnotations()
	// A project paused meanwhile needs clustering stopped: MOCO cannot cluster an offline cluster.
	offline, _, _ := unstructured.NestedBool(cluster.Object, "spec", "offline")
	if annotations[restoreStoppedWrites] == clusteringWasRunning && !offline && !ShutForRestore(cluster) {
		delete(annotations, mocoClusteringStopped)
	}
	delete(annotations, restoreStoppedWrites)
	delete(annotations, restoreOffline)
	delete(annotations, restoreReopening)
	changed.SetAnnotations(annotations)
	return changed, true
}

// ClusteringIsStopped says MOCO has confirmed that it no longer acts on the cluster.
func ClusteringIsStopped(cluster *unstructured.Unstructured) bool {
	conditions, _, _ := unstructured.NestedSlice(cluster.Object, statusField, mocoConditionsField)
	for _, raw := range conditions {
		condition, _ := raw.(map[string]interface{})
		if condition[mocoConditionTypeField] == mocoClusteringActive {
			return condition[statusField] == mocoConditionFalse
		}
	}
	return false
}

// WithClusteringHandedBack is a copy of the cluster MOCO acts on again, still
// marked as held by a restore: its database has not been read as writable.
func WithClusteringHandedBack(cluster *unstructured.Unstructured) (*unstructured.Unstructured, bool) {
	released, noted := WithoutClusteringStop(cluster)
	if !noted || released.GetAnnotations()[mocoClusteringStopped] != "" {
		return cluster, false
	}
	out := cluster.DeepCopy()
	annotations := out.GetAnnotations()
	delete(annotations, mocoClusteringStopped)
	out.SetAnnotations(annotations)
	return out, true
}
