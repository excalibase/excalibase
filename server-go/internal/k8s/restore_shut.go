package k8s

import "k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

// EXC-1293: a MySQL database rebuilt by a restore in place keeps MOCO's clustering stopped until its logins
// match the records. MOCO then labels no primary or replica, so no Service has an endpoint. The mark says this
// stop is the restore's: nothing but its admission may undo it.
const restoreShut = "excalibase.io/restore-shut"

// WithRestoreShut is a copy of the MySQLCluster that MOCO loads and leaves without clustering.
func WithRestoreShut(cluster *unstructured.Unstructured) *unstructured.Unstructured {
	changed := cluster.DeepCopy()
	annotations := changed.GetAnnotations()
	if annotations == nil {
		annotations = map[string]string{}
	}
	annotations[restoreShut], annotations[mocoClusteringStopped] = "true", "true"
	changed.SetAnnotations(annotations)
	return changed
}

// ShutForRestore says a restore rebuilt the cluster and has not admitted anyone to it.
func ShutForRestore(cluster *unstructured.Unstructured) bool {
	return cluster.GetAnnotations()[restoreShut] != ""
}

// WithoutRestoreShut is a copy of the cluster handed to MOCO's clustering; false when it is not shut.
func WithoutRestoreShut(cluster *unstructured.Unstructured) (*unstructured.Unstructured, bool) {
	if !ShutForRestore(cluster) {
		return cluster, false
	}
	changed := cluster.DeepCopy()
	annotations := changed.GetAnnotations()
	delete(annotations, restoreShut)
	delete(annotations, mocoClusteringStopped)
	changed.SetAnnotations(annotations)
	return changed, true
}
