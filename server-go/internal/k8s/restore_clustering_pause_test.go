package k8s

import (
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

func mocoCluster() *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "moco.cybozu.com/v1beta2", "kind": "MySQLCluster", "spec": map[string]interface{}{},
	}}
}

func TestRestoreClusteringStopIsUndoneAsItWasFound(t *testing.T) {
	running, _ := WithoutClusteringStop(WithClusteringStopped(mocoCluster()))
	if len(running.GetAnnotations()) != 0 {
		t.Errorf("a running cluster keeps %v", running.GetAnnotations())
	}
	stopped := mocoCluster()
	stopped.SetAnnotations(map[string]string{mocoClusteringStopped: "true"})
	// Stopped twice, as a second try does, the first finding is the one kept.
	after, _ := WithoutClusteringStop(WithClusteringStopped(WithClusteringStopped(stopped)))
	if after.GetAnnotations()[mocoClusteringStopped] != "true" || RestoreStoppedWrites(after) {
		t.Errorf("someone else's stop was lifted: %v", after.GetAnnotations())
	}
}

// A project paused since the restore stopped writes: MOCO cannot cluster an
// offline cluster (cybozu-go/moco#946), so the pause's stop stays.
func TestRestoreReleaseKeepsAPausedClusterStopped(t *testing.T) {
	paused := WithMySQLOffline(WithClusteringStopped(mocoCluster()), true)

	after, noted := WithoutClusteringStop(paused)

	if !noted || RestoreStoppedWrites(after) || after.GetAnnotations()[mocoClusteringStopped] != "true" {
		t.Errorf("annotations = %v", after.GetAnnotations())
	}
}
