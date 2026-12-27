package k8s

import (
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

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

const (
	copiesMarkAnnotation = "excalibase.io/copies-state"
	// copiesSinceAnnotation is when the mark was first set.
	copiesSinceAnnotation = "excalibase.io/copies-since"
)

// CopiesMarkOf is the cluster's mark.
func CopiesMarkOf(cluster *unstructured.Unstructured) CopiesMark {
	return CopiesMark(cluster.GetAnnotations()[copiesMarkAnnotation])
}

// CopiesMarkedSince is when the cluster got the mark it carries.
func CopiesMarkedSince(cluster *unstructured.Unstructured) (time.Time, bool) {
	since, err := time.Parse(time.RFC3339, cluster.GetAnnotations()[copiesSinceAnnotation])
	return since, err == nil
}

// restartCopiesClock starts the filling time of a marked cluster again: a paused
// database fills nothing.
func restartCopiesClock(cluster *unstructured.Unstructured) {
	annotations := cluster.GetAnnotations()
	if annotations[copiesSinceAnnotation] == "" {
		return
	}
	annotations[copiesSinceAnnotation] = time.Now().UTC().Format(time.RFC3339)
	cluster.SetAnnotations(annotations)
}

// WithCopiesMark is a copy of the cluster carrying that mark, and since when, and nothing else changed.
func WithCopiesMark(cluster *unstructured.Unstructured, mark CopiesMark) *unstructured.Unstructured {
	out := cluster.DeepCopy()
	annotations := out.GetAnnotations()
	if annotations == nil {
		annotations = map[string]string{}
	}
	if mark == CopiesSettled {
		delete(annotations, copiesMarkAnnotation)
		delete(annotations, copiesSinceAnnotation)
	} else {
		annotations[copiesMarkAnnotation] = string(mark)
		if annotations[copiesSinceAnnotation] == "" {
			annotations[copiesSinceAnnotation] = time.Now().UTC().Format(time.RFC3339)
		}
	}
	out.SetAnnotations(annotations)
	return out
}
