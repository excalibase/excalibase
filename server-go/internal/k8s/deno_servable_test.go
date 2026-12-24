package k8s

import (
	"context"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func readyRuntimePod(name string, spec DenoRuntimeSpec) *corev1.Pod {
	template := buildDenoDeployment(egressNS, spec).Spec.Template
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: egressNS, Labels: template.Labels, Annotations: template.Annotations},
		Spec:       template.Spec,
		Status:     corev1.PodStatus{Conditions: []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}},
	}
}

// EXC-1290: the pod that serves may go on serving only when everything that must be in force is in it
// already. Anything else, and anything that cannot be read, means wait.
func TestDenoRuntimeServable(t *testing.T) {
	wanted := DenoRuntimeSpec{Image: newRuntime, RuntimeSecret: "s", AllowedHosts: []string{"a.example.com"}}
	pod := func(change func(*DenoRuntimeSpec), edit func(*corev1.Pod)) *corev1.Pod {
		spec := wanted
		spec.Image = oldRuntime
		if change != nil {
			change(&spec)
		}
		p := readyRuntimePod("old", spec)
		if edit != nil {
			edit(p)
		}
		return p
	}
	now := metav1.Now()
	for name, tc := range map[string]struct {
		pods []*corev1.Pod
		want bool
	}{
		"only the image and size differ": {[]*corev1.Pod{pod(func(s *DenoRuntimeSpec) { s.Tier = "STANDARD" }, nil)}, true},
		"no pod":                         {nil, false},
		"not ready":                      {[]*corev1.Pod{pod(nil, func(p *corev1.Pod) { p.Status.Conditions = nil })}, false},
		"terminating":                    {[]*corev1.Pod{pod(nil, func(p *corev1.Pod) { p.DeletionTimestamp = &now; p.Finalizers = []string{"x/y"} })}, false},
		"another allowlist":              {[]*corev1.Pod{pod(func(s *DenoRuntimeSpec) { s.AllowedHosts = nil }, nil)}, false},
		"another secret":                 {[]*corev1.Pod{pod(func(s *DenoRuntimeSpec) { s.RuntimeSecret = "old" }, nil)}, false},
		"another sandbox class":          {[]*corev1.Pod{pod(func(s *DenoRuntimeSpec) { s.RuntimeClass = "other" }, nil)}, false},
		"no sandbox class":               {[]*corev1.Pod{pod(nil, func(p *corev1.Pod) { p.Spec.RuntimeClassName = nil })}, false},
		"another fence script": {[]*corev1.Pod{pod(nil, func(p *corev1.Pod) {
			p.Spec.InitContainers[0].Command = []string{"deno", "eval", "old"}
		})}, false},
		"no fence":            {[]*corev1.Pod{pod(nil, func(p *corev1.Pod) { p.Spec.InitContainers = nil })}, false},
		"not hardened":        {[]*corev1.Pod{pod(nil, func(p *corev1.Pod) { p.Spec.Containers[0].SecurityContext = nil })}, false},
		"one of two is stale": {[]*corev1.Pod{pod(nil, nil), readyRuntimePod("stale", DenoRuntimeSpec{Image: oldRuntime, RuntimeSecret: "s"})}, false},
	} {
		t.Run(name, func(t *testing.T) {
			c := clusterWithPods(t, tc.pods)
			got, err := c.DenoRuntimeServable(context.Background(), egressNS, wanted)
			if err != nil || got != tc.want {
				t.Fatalf("servable %v (%v), want %v", got, err, tc.want)
			}
		})
	}
}

func clusterWithPods(t *testing.T, pods []*corev1.Pod) *Client {
	t.Helper()
	c := newFakeClient()
	for _, p := range pods {
		if _, err := c.clientset.CoreV1().Pods(egressNS).Create(context.Background(), p, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	return c
}
