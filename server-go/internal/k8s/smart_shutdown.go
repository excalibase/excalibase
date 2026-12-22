package k8s

import "k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

// smartShutdownSeconds is how long an instance that is stopping waits for its
// sessions to end by themselves before it is stopped properly (a fast
// shutdown: still a clean one). CloudNativePG waits 180 s by default, and the
// platform's own pooled connections never end by themselves, so a one-copy
// database was away for all of it on every restart (EXC-1086). CloudNativePG
// drops the wait to 0 from 1.31 (pull request 11944). The instance manager
// reads the field as it stops; it is not in the pod's spec, so changing it
// restarts nothing. stopDelay, which bounds the clean stop, stays.
const smartShutdownSeconds = 15

const smartShutdownField = "smartShutdownTimeout"

func applySmartShutdown(spec map[string]interface{}) {
	spec[smartShutdownField] = int64(smartShutdownSeconds)
}

// WithSmartShutdown is a copy of the cluster with the platform's smart shutdown
// wait, and whether that differs from what it has.
func WithSmartShutdown(cluster *unstructured.Unstructured) (*unstructured.Unstructured, bool) {
	current, found, _ := unstructured.NestedInt64(cluster.Object, "spec", smartShutdownField)
	if found && current == smartShutdownSeconds {
		return cluster, false
	}
	changed := cluster.DeepCopy()
	_ = unstructured.SetNestedField(changed.Object, int64(smartShutdownSeconds), "spec", smartShutdownField)
	return changed, true
}
