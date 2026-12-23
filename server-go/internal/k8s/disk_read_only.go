package k8s

import (
	"encoding/json"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// The platform holds a database whose disk is nearly full read-only (EXC-1046). The setting is a
// cluster parameter, which CloudNativePG reloads without a restart and which reaches open sessions.
// It is only a default: a session can switch it off to delete data.
const (
	readOnlyParameter      = "default_transaction_read_only"
	tempFileLimitParameter = "temp_file_limit"
	diskReadOnlyAnnotation = "excalibase.io/disk-read-only"
)

// DiskReadOnly is why and since when the platform holds a cluster read-only.
type DiskReadOnly struct {
	Since time.Time `json:"since"`
	// Uploads says the disk filled with backup files that could not be uploaded, which is not the customer's doing.
	Uploads bool `json:"uploads,omitempty"`
	// WritersEnded says the transactions that were still writing have been ended.
	WritersEnded bool `json:"writersEnded,omitempty"`
}

// ReadDiskReadOnly is the platform's hold on the cluster; false when it holds none.
func ReadDiskReadOnly(cluster *unstructured.Unstructured) (DiskReadOnly, bool) {
	raw := cluster.GetAnnotations()[diskReadOnlyAnnotation]
	if raw == "" {
		return DiskReadOnly{}, false
	}
	var state DiskReadOnly
	// A note that cannot be read is still a hold: it is lifted by the same rule, from no known time.
	_ = json.Unmarshal([]byte(raw), &state)
	return state, true
}

// WithDiskReadOnly is a copy of the cluster held read-only, noted as state.
func WithDiskReadOnly(cluster *unstructured.Unstructured, state DiskReadOnly) *unstructured.Unstructured {
	changed := withParameter(cluster, readOnlyParameter, "on")
	raw, _ := json.Marshal(state)
	annotations := changed.GetAnnotations()
	if annotations == nil {
		annotations = map[string]string{}
	}
	annotations[diskReadOnlyAnnotation] = string(raw)
	changed.SetAnnotations(annotations)
	return changed
}

// WithoutDiskReadOnly is a copy of the cluster that takes writes again.
func WithoutDiskReadOnly(cluster *unstructured.Unstructured) *unstructured.Unstructured {
	changed := withParameter(cluster, readOnlyParameter, "")
	annotations := changed.GetAnnotations()
	delete(annotations, diskReadOnlyAnnotation)
	changed.SetAnnotations(annotations)
	return changed
}

// WithTempFileLimit is a copy of the cluster whose sessions may each write at most limit of temporary
// files, and whether that differs from what it has. An empty limit removes the setting.
func WithTempFileLimit(cluster *unstructured.Unstructured, limit string) (*unstructured.Unstructured, bool) {
	spec, _, _ := unstructured.NestedMap(cluster.Object, "spec")
	current, present := postgresParameters(spec)[tempFileLimitParameter].(string)
	if current == limit && (present || limit == "") {
		return cluster, false
	}
	return withParameter(cluster, tempFileLimitParameter, limit), true
}

func withParameter(cluster *unstructured.Unstructured, name, value string) *unstructured.Unstructured {
	changed := cluster.DeepCopy()
	spec, _, _ := unstructured.NestedMap(changed.Object, "spec")
	if spec == nil {
		spec = map[string]interface{}{}
	}
	params := postgresParameters(spec)
	if value == "" {
		delete(params, name)
	} else {
		params[name] = value
	}
	setPostgresParameters(spec, params)
	_ = unstructured.SetNestedMap(changed.Object, spec, "spec")
	return changed
}
