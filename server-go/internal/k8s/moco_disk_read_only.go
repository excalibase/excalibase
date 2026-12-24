package k8s

import (
	"encoding/json"
	"maps"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// MySQL has no read-only setting a customer can still delete under, so the hold is the customer
// logins' rights (service.MySQLDiskGuard); the cluster only records it (EXC-1260).

// WithMySQLDiskReadOnly is a copy of the MySQLCluster noted as held read-only.
func WithMySQLDiskReadOnly(cluster *unstructured.Unstructured, state DiskReadOnly) *unstructured.Unstructured {
	changed := cluster.DeepCopy()
	raw, _ := json.Marshal(state)
	annotations := maps.Clone(changed.GetAnnotations())
	if annotations == nil {
		annotations = map[string]string{}
	}
	annotations[diskReadOnlyAnnotation] = string(raw)
	changed.SetAnnotations(annotations)
	return changed
}

// WithoutMySQLDiskReadOnly is a copy of the MySQLCluster with no hold noted.
func WithoutMySQLDiskReadOnly(cluster *unstructured.Unstructured) *unstructured.Unstructured {
	changed := cluster.DeepCopy()
	annotations := changed.GetAnnotations()
	delete(annotations, diskReadOnlyAnnotation)
	changed.SetAnnotations(annotations)
	return changed
}
