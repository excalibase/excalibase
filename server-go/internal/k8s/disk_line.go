package k8s

import (
	"encoding/json"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// diskLineAnnotation is where a database stands that was lifted from read-only while its files were
// still over the plan's disk, because there was room inside them (EXC-1260).
const diskLineAnnotation = "excalibase.io/disk-line"

// DiskLine is that note: Files is the size its files may reach before it is held again, Used what they
// held less the free room inside them when it was lifted. It lives on the cluster, so that a restart of
// the platform does not forget it.
type DiskLine struct {
	Files int64 `json:"files"`
	Used  int64 `json:"used"`
}

// ReadDiskLine is the cluster's note, zero when it has none or one that cannot be read.
func ReadDiskLine(cluster *unstructured.Unstructured) DiskLine {
	var line DiskLine
	if err := json.Unmarshal([]byte(cluster.GetAnnotations()[diskLineAnnotation]), &line); err != nil {
		return DiskLine{}
	}
	return line
}

// WithDiskLine is a copy of the cluster that carries the note.
func WithDiskLine(cluster *unstructured.Unstructured, line DiskLine) *unstructured.Unstructured {
	changed := cluster.DeepCopy()
	raw, _ := json.Marshal(line)
	annotations := changed.GetAnnotations()
	if annotations == nil {
		annotations = map[string]string{}
	}
	annotations[diskLineAnnotation] = string(raw)
	changed.SetAnnotations(annotations)
	return changed
}

// WithoutDiskLine is a copy of the cluster without it.
func WithoutDiskLine(cluster *unstructured.Unstructured) *unstructured.Unstructured {
	changed := cluster.DeepCopy()
	annotations := changed.GetAnnotations()
	delete(annotations, diskLineAnnotation)
	changed.SetAnnotations(annotations)
	return changed
}
