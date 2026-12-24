package k8s

import (
	"fmt"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// parallelWALUploads is how many log files a database uploads at once. With two, a fast import
// writes log far faster than it leaves the disk, and the files waiting fill the volume (EXC-1260).
const parallelWALUploads = int64(8)

// The ObjectStore fields for how log files are uploaded.
const (
	walUploadKey   = "wal"
	maxParallelKey = "maxParallel"
)

// WithParallelWALUploads returns a copy of an ObjectStore that uploads at least parallelWALUploads
// log files at once, and whether that changed anything. The plugin reads the setting at each upload,
// so a running database takes it without a restart. current is not modified.
func WithParallelWALUploads(current *unstructured.Unstructured) (*unstructured.Unstructured, bool, error) {
	fields := []string{objectStoreSpec, objectStoreConfig, walUploadKey, maxParallelKey}
	held, _, err := unstructured.NestedInt64(current.Object, fields...)
	if err != nil {
		return nil, false, fmt.Errorf("backup store %s: %w", current.GetName(), err)
	}
	if held >= parallelWALUploads {
		return current, false, nil
	}
	next := current.DeepCopy()
	if err := unstructured.SetNestedField(next.Object, parallelWALUploads, fields...); err != nil {
		return nil, false, fmt.Errorf("backup store %s: %w", current.GetName(), err)
	}
	return next, true, nil
}
