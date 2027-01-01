package k8s

import (
	"slices"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// UnmatchedHoldLines keep a database a restore has rebuilt shut to the network until its logins match the
// records (EXC-1293). Written as address ranges, so that a restore's own close and reopen (RestoreRejectLine)
// never takes them out, and local scripts still run.
var UnmatchedHoldLines = []string{"host all all 0.0.0.0/0 reject", "host all all ::/0 reject"}

// WithUnmatchedHold is a copy of the cluster with those lines first.
func WithUnmatchedHold(cluster *unstructured.Unstructured) *unstructured.Unstructured {
	out, _ := WithoutUnmatchedHold(cluster)
	out = out.DeepCopy()
	lines, _, _ := unstructured.NestedStringSlice(out.Object, "spec", postgresqlField, pgHBAField)
	_ = unstructured.SetNestedStringSlice(out.Object, slices.Concat(UnmatchedHoldLines, lines), "spec", postgresqlField, pgHBAField)
	return out
}

// WithoutUnmatchedHold is a copy of the cluster with those lines taken out, and whether it had one.
func WithoutUnmatchedHold(cluster *unstructured.Unstructured) (*unstructured.Unstructured, bool) {
	lines, _, _ := unstructured.NestedStringSlice(cluster.Object, "spec", postgresqlField, pgHBAField)
	kept := slices.DeleteFunc(slices.Clone(lines), func(line string) bool { return slices.Contains(UnmatchedHoldLines, line) })
	if len(kept) == len(lines) {
		return cluster, false
	}
	out := cluster.DeepCopy()
	_ = unstructured.SetNestedStringSlice(out.Object, kept, "spec", postgresqlField, pgHBAField)
	return out, true
}

// ShutSinceRebuilt says nobody was let into this cluster over the network since a restore built it: both lines come before
// every other. They are only ever written on the cluster a restore creates, and their removal is what opens it.
func ShutSinceRebuilt(cluster *unstructured.Unstructured) bool {
	lines, _, _ := unstructured.NestedStringSlice(cluster.Object, "spec", postgresqlField, pgHBAField)
	return len(lines) >= len(UnmatchedHoldLines) && slices.Equal(lines[:len(UnmatchedHoldLines)], UnmatchedHoldLines)
}
