package k8s

import (
	"bytes"
	"context"
	"encoding/json"
	"log"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// ClusterChangedAnnotation is when the platform last changed what a database cluster runs: its spec, or a
// restart asked for, except what a running database takes without one. A resize, a plan change and an upgrade restart copies, so "no copy up" just after one is
// not yet an outage (EXC-1202).
const ClusterChangedAnnotation = "excalibase.io/changed-at"

const restartedAtAnnotation = "kubectl.kubernetes.io/restartedAt"

// ClusterChangedAt is the zero time for a cluster that carries no note.
func ClusterChangedAt(cluster *unstructured.Unstructured) time.Time {
	at, err := time.Parse(time.RFC3339, cluster.GetAnnotations()[ClusterChangedAnnotation])
	if err != nil {
		return time.Time{}
	}
	return at
}

// MarkClusterChanged notes on the cluster, before it is written, that what it runs is about to change.
func MarkClusterChanged(cluster *unstructured.Unstructured) {
	annotations := cluster.GetAnnotations()
	if annotations == nil {
		annotations = map[string]string{}
	}
	annotations[ClusterChangedAnnotation] = time.Now().UTC().Format(time.RFC3339)
	cluster.SetAnnotations(annotations)
}

// noteChange is obj carrying the note, when it is a database cluster and the write changes what runs. A
// cluster that cannot be read is written as given: the write itself then says what is wrong.
func (c *Client) noteChange(ctx context.Context, gvr schema.GroupVersionResource, namespace string, obj *unstructured.Unstructured) *unstructured.Unstructured {
	if gvr != CNPGClusterGVR && gvr != MOCOClusterGVR {
		return obj
	}
	live, err := c.GetCRD(ctx, gvr, namespace, obj.GetName())
	if err != nil {
		log.Printf("WARN: read %s/%s before changing it: %v", namespace, obj.GetName(), err)
		return obj
	}
	if bytes.Equal(whatRuns(live), whatRuns(obj)) {
		return obj
	}
	noted := obj.DeepCopy()
	MarkClusterChanged(noted)
	return noted
}

const pgIdentField = "pg_ident"

// reloadedInPlace is what CloudNativePG applies to a running database without restarting a copy: the login
// rules and the name map are reloaded, and managed roles and services are reconciled beside it (EXC-1241).
var reloadedInPlace = [][]string{{postgresqlField, pgHBAField}, {postgresqlField, pgIdentField}, {"managed"}}

// whatRuns is the parts of a cluster whose change restarts copies, in one comparable form.
func whatRuns(cluster *unstructured.Unstructured) []byte {
	encoded, err := json.Marshal([]any{cluster.Object["spec"], cluster.GetAnnotations()[restartedAtAnnotation]})
	if err != nil {
		return nil
	}
	// Trimmed on a decoded copy: a spec built in Go may hold types that cannot be deep-copied.
	var parts []any
	if err := json.Unmarshal(encoded, &parts); err != nil {
		return nil
	}
	if spec, ok := parts[0].(map[string]any); ok {
		for _, path := range reloadedInPlace {
			unstructured.RemoveNestedField(spec, path...)
		}
	}
	trimmed, err := json.Marshal(parts)
	if err != nil {
		return nil
	}
	return trimmed
}
