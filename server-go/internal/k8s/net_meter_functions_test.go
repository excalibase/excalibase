package k8s

import (
	"context"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
)

func functionPod(name, namespace string, labels map[string]string, phase corev1.PodPhase) *corev1.Pod {
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace, Labels: labels, UID: types.UID("uid-" + name)},
		Spec:       corev1.PodSpec{NodeName: "node-1"},
		Status:     corev1.PodStatus{Phase: phase},
	}
}

func TestOnlyLiveFunctionRuntimePodsAreListedForMetering(t *testing.T) {
	c := newFakeClient()
	runtimeLabels := map[string]string{"app": denoRuntimeName, "excalibase.io/component": "edgefn"}
	for _, pod := range []*corev1.Pod{
		functionPod("live", "ns-a", runtimeLabels, corev1.PodRunning),
		functionPod("done", "ns-b", runtimeLabels, corev1.PodSucceeded),
		functionPod("failed", "ns-c", runtimeLabels, corev1.PodFailed),
		functionPod("other", "ns-d", map[string]string{"app": "something-else"}, corev1.PodRunning),
	} {
		if _, err := c.clientset.CoreV1().Pods(pod.Namespace).Create(context.Background(), pod, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	pods, err := c.FunctionPods(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(pods) != 1 || pods[0].UID != "uid-live" || pods[0].Namespace != "ns-a" || pods[0].NodeName != "node-1" {
		t.Errorf("pods %+v", pods)
	}
}
