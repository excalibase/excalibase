package k8s

import (
	"context"
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

func nodeWith(name string, unschedulable bool) *corev1.Node {
	return &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: name},
		Spec:       corev1.NodeSpec{Unschedulable: unschedulable},
		Status: corev1.NodeStatus{Allocatable: corev1.ResourceList{
			corev1.ResourceCPU: resource.MustParse("4"), corev1.ResourceMemory: resource.MustParse("8Gi"),
		}},
	}
}

func requestingPod(name, node string, phase corev1.PodPhase) *corev1.Pod {
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "ns"},
		Spec: corev1.PodSpec{NodeName: node, Containers: []corev1.Container{{Name: "c", Resources: corev1.ResourceRequirements{
			Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("500m"), corev1.ResourceMemory: resource.MustParse("512Mi")},
		}}}},
		Status: corev1.PodStatus{Phase: phase},
	}
}

func TestGetNodeCapacityReadsOneServersPods(t *testing.T) {
	cs := fake.NewClientset(nodeWith("a", false), nodeWith("cordoned", true),
		requestingPod("one", "a", corev1.PodRunning), requestingPod("done", "a", corev1.PodSucceeded), requestingPod("elsewhere", "b", corev1.PodRunning))
	var selector string
	cs.PrependReactor("list", "pods", func(action k8stesting.Action) (bool, runtime.Object, error) {
		selector = action.(k8stesting.ListAction).GetListRestrictions().Fields.String()
		return false, nil, nil
	})
	client := NewClientFromInterfaces(cs, nil)
	node, err := client.GetNodeCapacity(context.Background(), "a")
	if err != nil {
		t.Fatal(err)
	}
	if node.AllocatableCPUMilli != 4000 || node.RequestedCPUMilli != 500 || node.RequestedMemBytes != 512<<20 || node.Pods != 1 {
		t.Fatalf("got %+v", node)
	}
	if selector != "spec.nodeName=a" {
		t.Fatalf("listed pods with %q, want this server's only", selector)
	}
	for _, name := range []string{"cordoned", "missing"} {
		if _, err := client.GetNodeCapacity(context.Background(), name); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}
