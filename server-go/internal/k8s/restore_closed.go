package k8s

import (
	"slices"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// restoreClosedAnnotation marks a cluster whose pg_hba a restore closed, so
// that only its own line is ever taken out again (EXC-1219).
const restoreClosedAnnotation = "excalibase.io/restore-closed"

// RestoreRejectLine refuses every network login; replication has its own lines.
const RestoreRejectLine = "host all all all reject"

// WithRestoreClosed is a copy of the cluster that lets no one in over the
// network: the line comes first, so no later line is ever reached.
func WithRestoreClosed(cluster *unstructured.Unstructured) *unstructured.Unstructured {
	out := cluster.DeepCopy()
	annotations := out.GetAnnotations()
	if annotations == nil {
		annotations = map[string]string{}
	}
	if annotations[restoreClosedAnnotation] != "" {
		return out
	}
	annotations[restoreClosedAnnotation] = "true"
	out.SetAnnotations(annotations)
	lines, _, _ := unstructured.NestedStringSlice(out.Object, "spec", postgresqlField, pgHBAField)
	_ = unstructured.SetNestedStringSlice(out.Object, append([]string{RestoreRejectLine}, lines...), "spec", postgresqlField, pgHBAField)
	return out
}

// WithoutRestoreClosed is a copy of the cluster with the restore's line taken
// out, and whether it had one.
func WithoutRestoreClosed(cluster *unstructured.Unstructured) (*unstructured.Unstructured, bool) {
	annotations := cluster.GetAnnotations()
	if annotations[restoreClosedAnnotation] == "" {
		return cluster, false
	}
	out := cluster.DeepCopy()
	delete(annotations, restoreClosedAnnotation)
	out.SetAnnotations(annotations)
	lines, _, _ := unstructured.NestedStringSlice(out.Object, "spec", postgresqlField, pgHBAField)
	if i := slices.Index(lines, RestoreRejectLine); i >= 0 {
		lines = slices.Delete(lines, i, i+1)
	}
	_ = unstructured.SetNestedStringSlice(out.Object, lines, "spec", postgresqlField, pgHBAField)
	return out, true
}
