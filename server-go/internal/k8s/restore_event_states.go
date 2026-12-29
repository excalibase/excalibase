package k8s

import "k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

// EXC-1378: a restored database's events are still to be looked at. The mark is made with the restoring cluster,
// so a cluster restored before it is left as it is.
const eventsPendingAnnotation = "excalibase.io/events-to-restore"

func withEventsPending(cluster *unstructured.Unstructured) *unstructured.Unstructured {
	marked := cluster.DeepCopy()
	annotations := marked.GetAnnotations()
	if annotations == nil {
		annotations = map[string]string{}
	}
	annotations[eventsPendingAnnotation] = "true"
	marked.SetAnnotations(annotations)
	return marked
}

// EventsPending says a restored cluster's events are still to be looked at.
func EventsPending(cluster *unstructured.Unstructured) bool {
	_, pending := cluster.GetAnnotations()[eventsPendingAnnotation]
	return pending
}

// WithoutEventsPending is a copy of the cluster whose events need no first look.
func WithoutEventsPending(cluster *unstructured.Unstructured) (*unstructured.Unstructured, bool) {
	cleared := cluster.DeepCopy()
	annotations := cleared.GetAnnotations()
	delete(annotations, eventsPendingAnnotation)
	cleared.SetAnnotations(annotations)
	return cleared, EventsPending(cluster)
}
