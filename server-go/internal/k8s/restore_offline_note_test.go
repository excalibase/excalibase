package k8s

import (
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// EXC-1219: the note of an only copy taken offline keeps the scheduler as it
// was first found, survives a handing back, and goes with the stop's record.
func TestOfflineNoteKeepsTheFirstAnswerAndGoesWithTheStop(t *testing.T) {
	cluster := &unstructured.Unstructured{Object: map[string]interface{}{"spec": map[string]interface{}{}}}

	noted := WithClusteringStopped(WithOfflineNoted(WithOfflineNoted(cluster, "ON"), "OFF"))
	handed, _ := WithClusteringHandedBack(noted)
	released, _ := WithoutClusteringStop(noted)

	if events, ok := OfflineNoted(handed); !ok || events != "ON" {
		t.Errorf("handed back: %q %v", events, ok)
	}
	if _, ok := OfflineNoted(released); ok || RestoreStoppedWrites(released) {
		t.Errorf("released: %v", released.GetAnnotations())
	}
	if _, ok := OfflineNoted(cluster); ok {
		t.Error("the cluster asked about was changed")
	}
}
