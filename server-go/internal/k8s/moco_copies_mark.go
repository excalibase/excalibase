package k8s

import "k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

// CopiesMark says where a MySQL database is with the copies it is getting.
type CopiesMark string

const (
	// CopiesFilling is a database whose new copies are not all connected: its
	// primary does not wait for them.
	CopiesFilling CopiesMark = "filling"
	// CopiesRestoring is a database whose copies are full: every instance is
	// told to wait for them again, and none is told to stop any more.
	CopiesRestoring CopiesMark = "restoring"
	// CopiesSettled is a database with nothing to do; it carries no mark.
	CopiesSettled CopiesMark = ""
)

const copiesMarkAnnotation = "excalibase.io/copies-state"

// CopiesMarkOf is the cluster's mark.
func CopiesMarkOf(cluster *unstructured.Unstructured) CopiesMark {
	return CopiesMark(cluster.GetAnnotations()[copiesMarkAnnotation])
}

// WithCopiesMark is a copy of the cluster carrying that mark and nothing else changed.
func WithCopiesMark(cluster *unstructured.Unstructured, mark CopiesMark) *unstructured.Unstructured {
	out := cluster.DeepCopy()
	annotations := out.GetAnnotations()
	if annotations == nil {
		annotations = map[string]string{}
	}
	if mark == CopiesSettled {
		delete(annotations, copiesMarkAnnotation)
	} else {
		annotations[copiesMarkAnnotation] = string(mark)
	}
	out.SetAnnotations(annotations)
	return out
}
