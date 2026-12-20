package k8s

import (
	"reflect"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// livenessKillGraceSeconds is how long the kubelet waits, after the liveness
// probe kills a Postgres container, before it sends SIGKILL. CloudNativePG
// gives the pod stopDelay (1800 s) for that, and a manager that failed its
// probe usually cannot use the time: it is frozen, or blocked after a failover
// (cloudnative-pg issue 11982, open: the former primary's reconcile blocks on
// an unbuffered channel while the manager shuts down, on 1.30.1 with the
// Barman Cloud plugin). The database then stays one copy short until the
// grace period ends, 1800 s by default (k3d, 1.30.1: 1802 s measured).
//
// 5 s is the primary lease duration (15 s) minus the renew deadline (10 s): the
// value CloudNativePG itself sets on this probe from 1.31 (pull request 12117,
// issue 12116), so a later operator upgrade does not roll these clusters a
// second time, and the old primary is dead before a replica can be promoted.
// It matters for safety too: until the kill, an old primary's open sessions can
// still commit while the new one takes writes.
//
// Only this kill changes. A delete, drain, restart, switchover, pause or
// upgrade keeps the pod's own grace period, so a clean stop of a large or an
// unarchivable database is not cut (k3d: 30 s to stop with 1 GB of unflushed
// pages, 80 s with 243 WAL files the store would not take). A liveness kill
// that does cut a stop loses nothing committed: the WAL is on the disk, crash
// recovery replays it, and files not yet archived stay marked for the archiver
// after the restart.
const livenessKillGraceSeconds = 5

const livenessGraceField = "terminationGracePeriodSeconds"

// applyLivenessKillGrace sets the liveness probe's grace period in spec,
// keeping the rest of the probe and a value already there.
func applyLivenessKillGrace(spec map[string]interface{}) {
	probes, _, _ := unstructured.NestedMap(spec, probesField)
	if probes == nil {
		probes = map[string]interface{}{}
	}
	liveness, _ := probes["liveness"].(map[string]interface{})
	if liveness == nil {
		liveness = map[string]interface{}{}
	}
	if _, set := liveness[livenessGraceField]; !set {
		liveness[livenessGraceField] = int64(livenessKillGraceSeconds)
	}
	probes["liveness"] = liveness
	spec[probesField] = probes
}

// WithLivenessKillGrace is a copy of the cluster with the liveness kill's grace
// period set, and whether that differs from what it has. A change rolls the
// cluster's pods, so callers apply it only where the pods restart anyway.
func WithLivenessKillGrace(cluster *unstructured.Unstructured) (*unstructured.Unstructured, bool) {
	changed := cluster.DeepCopy()
	spec, _, _ := unstructured.NestedMap(changed.Object, "spec")
	if spec == nil {
		spec = map[string]interface{}{}
	}
	before, _, _ := unstructured.NestedMap(spec, probesField)
	applyLivenessKillGrace(spec)
	if reflect.DeepEqual(before, spec[probesField]) {
		return cluster, false
	}
	_ = unstructured.SetNestedMap(changed.Object, spec, "spec")
	return changed, true
}
