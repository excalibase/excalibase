package warmpool

import (
	"context"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
)

func TestKubePodsTellsWhenItsPodChanges(t *testing.T) {
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: testPod, Namespace: testNamespace}}
	client := fake.NewClientset(pod)
	steps := &KubeSteps{pods: NewKubePods(client)}
	changes, stop := steps.PodChanges(context.Background(), testNamespace, testPod)
	defer stop()
	pod.Labels = map[string]string{"changed": "yes"}
	if _, err := client.CoreV1().Pods(testNamespace).Update(context.Background(), pod, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	select {
	case _, open := <-changes:
		if !open {
			t.Fatal("the watch ended")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("no change told")
	}
}
