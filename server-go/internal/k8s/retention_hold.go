package k8s

import "k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

// heldRetentionAnnotation remembers a backup store's retention policy while it is held.
const heldRetentionAnnotation = "excalibase.io/held-retention"

const retentionPolicyField = "retentionPolicy"

// HoldRetention takes the retention policy off an ObjectStore (hold), so the Barman Cloud plugin deletes
// nothing from it, or puts the remembered one back. changed is false when there was nothing to do; store is
// not modified.
func HoldRetention(store *unstructured.Unstructured, hold bool) (next *unstructured.Unstructured, changed bool) {
	next = store.DeepCopy()
	annotations := next.GetAnnotations()
	if annotations == nil {
		annotations = map[string]string{}
	}
	policy, _, _ := unstructured.NestedString(next.Object, "spec", retentionPolicyField)
	held := annotations[heldRetentionAnnotation]
	switch {
	case hold && policy != "":
		annotations[heldRetentionAnnotation] = policy
		unstructured.RemoveNestedField(next.Object, "spec", retentionPolicyField)
	case !hold && held != "":
		delete(annotations, heldRetentionAnnotation)
		if err := unstructured.SetNestedField(next.Object, held, "spec", retentionPolicyField); err != nil {
			return store, false
		}
	default:
		return store, false
	}
	next.SetAnnotations(annotations)
	return next, true
}
