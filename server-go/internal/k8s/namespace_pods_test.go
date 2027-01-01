package k8s

import (
	"context"
	"testing"

	corev1 "k8s.io/api/core/v1"
)

// The pods that hold a slot are counted by namespace too, so a resume knows which of an earlier one's pods are up.
func TestGetClusterCapacity_CountsPodsByNamespace(t *testing.T) {
	onNode := func(name, namespace string) *corev1.Pod {
		pod := podWithRequests(name, namespace, corev1.PodRunning, 100, 1<<20)
		pod.Spec.NodeName = "n1"
		return pod
	}
	c := newFakeClient(node("n1", 4000, 8<<30, false), onNode("a", "t1"), onNode("b", "t1"), onNode("c", "t2"),
		podWithRequests("waiting", "t3", corev1.PodPending, 100, 1<<20))

	got, err := c.GetClusterCapacity(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if got.Pods != 3 || got.PodsIn["t1"] != 2 || got.PodsIn["t2"] != 1 || got.PodsIn["t3"] != 0 {
		t.Fatalf("pods = %d, by namespace %v", got.Pods, got.PodsIn)
	}
}
