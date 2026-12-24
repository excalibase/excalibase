package k8s

import (
	"encoding/json"
	"maps"
	"reflect"
	"time"

	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// PlanChange is a move onto a plan that the owner asked to have made later. It
// is noted on the database's own cluster, so it goes when the database goes,
// and the write that resizes the database removes it (EXC-1086).
type PlanChange struct {
	ProjectID string    `json:"projectId"`
	Tier      string    `json:"tier"`
	At        time.Time `json:"at"`
	// Missed is set when the change could not be made at its time.
	Missed bool `json:"missed,omitempty"`
}

const planChangeAnnotation = "excalibase.io/plan-change"

const (
	instancesSpecField = "instances"
	replicasSpecField  = "replicas"
	resourceRequests   = "requests"
)

// ReadPlanChange is the change noted on the cluster; false when there is none
// or it cannot be read, which never resizes anything.
func ReadPlanChange(cluster *unstructured.Unstructured) (*PlanChange, bool) {
	raw := cluster.GetAnnotations()[planChangeAnnotation]
	if raw == "" {
		return nil, false
	}
	var change PlanChange
	if err := json.Unmarshal([]byte(raw), &change); err != nil {
		return nil, false
	}
	return &change, true
}

// WithPlanChange is a copy of the cluster noting change, or nothing when nil.
func WithPlanChange(cluster *unstructured.Unstructured, change *PlanChange) *unstructured.Unstructured {
	changed := cluster.DeepCopy()
	annotations := maps.Clone(changed.GetAnnotations())
	if annotations == nil {
		annotations = map[string]string{}
	}
	delete(annotations, planChangeAnnotation)
	if change != nil {
		// A struct of strings, a time and a bool always marshals.
		raw, _ := json.Marshal(change)
		annotations[planChangeAnnotation] = string(raw)
	}
	changed.SetAnnotations(annotations)
	return changed
}

// restartingParameters are the Postgres settings a plan sets that only take
// effect with a restart.
var restartingParameters = []string{"max_connections", "shared_buffers"}

// PlanChangeRestarts reports whether going from current to next takes a
// database with one copy away while it restarts. With more copies the operator
// switches over, so clients only reconnect.
func PlanChangeRestarts(current, next *unstructured.Unstructured) bool {
	copies, _, _ := unstructured.NestedInt64(current.Object, "spec", instancesSpecField)
	if copies > 1 {
		return false
	}
	if !sameResources(current, next) {
		return true
	}
	for _, field := range []string{probesField, affinityField} {
		before, _, _ := unstructured.NestedMap(current.Object, "spec", field)
		after, _, _ := unstructured.NestedMap(next.Object, "spec", field)
		if !reflect.DeepEqual(before, after) {
			return true
		}
	}
	for _, name := range restartingParameters {
		before, _, _ := unstructured.NestedString(current.Object, "spec", postgresqlField, pluginParametersKey, name)
		after, _, _ := unstructured.NestedString(next.Object, "spec", postgresqlField, pluginParametersKey, name)
		if before != after {
			return true
		}
	}
	return false
}

// sameResources compares CPU and memory by value: "0.5" and "500m" are one size.
func sameResources(current, next *unstructured.Unstructured) bool {
	for _, kind := range []string{resourceRequests, resourceLimits} {
		for _, name := range []string{"cpu", resourceMemory} {
			before, _, _ := unstructured.NestedString(current.Object, "spec", resourcesField, kind, name)
			after, _, _ := unstructured.NestedString(next.Object, "spec", resourcesField, kind, name)
			if !sameQuantity(before, after) {
				return false
			}
		}
	}
	return true
}

func sameQuantity(before, after string) bool {
	if before == after {
		return true
	}
	was, wasErr := resource.ParseQuantity(before)
	is, isErr := resource.ParseQuantity(after)
	return wasErr == nil && isErr == nil && was.Cmp(is) == 0
}
