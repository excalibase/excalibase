package k8s

import (
	"context"
	"errors"
	"slices"
	"testing"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

func TestDeleteJobWithPodsTakesItsPodsAndIgnoresAGoneJob(t *testing.T) {
	clientset := fake.NewClientset(&batchv1.Job{ObjectMeta: metav1.ObjectMeta{Namespace: "ns", Name: "j"}})
	c := &Client{clientset: clientset}

	for range 2 {
		if err := c.DeleteJobWithPods(context.Background(), "ns", "j"); err != nil {
			t.Fatal(err)
		}
	}

	first, ok := clientset.Actions()[0].(k8stesting.DeleteAction)
	if !ok {
		t.Fatalf("actions = %v", clientset.Actions())
	}
	if policy := first.GetDeleteOptions().PropagationPolicy; policy == nil || *policy != metav1.DeletePropagationBackground {
		t.Fatalf("propagation = %v, want background", policy)
	}
}

func TestDeletePodIgnoresAGonePod(t *testing.T) {
	c := &Client{clientset: fake.NewClientset(&corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: "ns", Name: "p"}})}

	for range 2 {
		if err := c.DeletePod(context.Background(), "ns", "p"); err != nil {
			t.Fatal(err)
		}
	}
}

func TestARefusedDeleteIsReported(t *testing.T) {
	refused := errors.New("refused")
	clientset := fake.NewClientset()
	clientset.PrependReactor("delete", "*", func(k8stesting.Action) (bool, runtime.Object, error) { return true, nil, refused })
	c := &Client{clientset: clientset}

	if err := c.DeleteJobWithPods(context.Background(), "ns", "j"); !errors.Is(err, refused) {
		t.Errorf("job: %v", err)
	}
	if err := c.DeletePod(context.Background(), "ns", "p"); !errors.Is(err, refused) {
		t.Errorf("pod: %v", err)
	}
}

// The mock drops what is deleted, as the cluster does, and records the call.
func TestMockDeletesJobsAndPods(t *testing.T) {
	m := NewMockClient()
	m.Pods = map[string][]corev1.Pod{"ns": {{ObjectMeta: metav1.ObjectMeta{Name: "p"}}, {ObjectMeta: metav1.ObjectMeta{Name: "q"}}}}

	if err := m.DeleteJobWithPods(context.Background(), "ns", "j"); err != nil {
		t.Fatal(err)
	}
	if err := m.DeletePod(context.Background(), "ns", "p"); err != nil {
		t.Fatal(err)
	}

	if left := m.Pods["ns"]; len(left) != 1 || left[0].Name != "q" {
		t.Fatalf("pods left = %v", left)
	}
	if !slices.Contains(m.Calls, "DeleteJobWithPods:ns/j") || !slices.Contains(m.Calls, "DeletePod:ns/p") {
		t.Fatalf("calls = %v", m.Calls)
	}
	m.DeletePodError = errors.New("down")
	if err := m.DeletePod(context.Background(), "ns", "q"); err == nil {
		t.Fatal("the set error was not returned")
	}
}
