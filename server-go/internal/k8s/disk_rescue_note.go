package k8s

import "k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

// diskRescueAnnotation notes on the cluster that its one extra gigabyte was asked for, and the disk it
// was asked to have. It is written in the same update as the disk, so the two cannot disagree.
const diskRescueAnnotation = "excalibase.io/disk-rescue"

// DiskRescue is the disk asked for with the extra gigabyte; false when none was ever asked.
func DiskRescue(cluster *unstructured.Unstructured) (string, bool) {
	size, given := cluster.GetAnnotations()[diskRescueAnnotation]
	return size, given
}

// WithDiskRescue is a copy of the cluster asking for size as its rescued disk.
func WithDiskRescue(cluster *unstructured.Unstructured, size string) *unstructured.Unstructured {
	changed := WithStorageSize(cluster, size)
	annotations := changed.GetAnnotations()
	if annotations == nil {
		annotations = map[string]string{}
	}
	annotations[diskRescueAnnotation] = size
	changed.SetAnnotations(annotations)
	return changed
}
