package k8s

import (
	"reflect"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// CNPG 1.30 checks startup and readiness every 10 s, so a woken cluster is
// first seen Ready about 11 s in; at 1 s the first query lands in about 4 s
// (EXC-986 spike). The startup failureThreshold stays unset: the operator then
// derives it from the start delay after applying our period (pkg/specs/pods.go in
// v1.30.1), so 3600 checks at 1 s, the same hour. The
// readiness threshold is 5 (5 s), so a crashed primary leaves the Service in about 5 s instead of 25 and
// CNPG decides on a failover sooner (staging round 4b; the 10 s default tolerated 30 s).
const (
	fastProbePeriodSeconds        = 1
	fastReadinessFailureThreshold = 5
	probePeriodSeconds            = "periodSeconds"
)

func fastWakeProbes() map[string]interface{} {
	return map[string]interface{}{
		"startup": map[string]interface{}{probePeriodSeconds: int64(fastProbePeriodSeconds)},
		"readiness": map[string]interface{}{
			probePeriodSeconds: int64(fastProbePeriodSeconds),
			"failureThreshold": int64(fastReadinessFailureThreshold),
		},
	}
}

// applyFastWakeProbes sets the startup and readiness probes in spec, keeping
// any other probe (liveness) already there.
func applyFastWakeProbes(spec map[string]interface{}) {
	probes, _, _ := unstructured.NestedMap(spec, "probes")
	if probes == nil {
		probes = map[string]interface{}{}
	}
	for name, probe := range fastWakeProbes() {
		probes[name] = probe
	}
	spec["probes"] = probes
}

// WithFastWakeProbes is a copy of the cluster with the 1 s startup and
// readiness probes, and whether that differs from what it has. A change rolls
// the cluster's pods, so callers apply it only where the pods restart anyway.
func WithFastWakeProbes(cluster *unstructured.Unstructured) (*unstructured.Unstructured, bool) {
	changed := cluster.DeepCopy()
	spec, _, _ := unstructured.NestedMap(changed.Object, "spec")
	if spec == nil {
		spec = map[string]interface{}{}
	}
	before, _, _ := unstructured.NestedMap(spec, "probes")
	applyFastWakeProbes(spec)
	if reflect.DeepEqual(before, spec["probes"]) {
		return cluster, false
	}
	_ = unstructured.SetNestedMap(changed.Object, spec, "spec")
	return changed, true
}
