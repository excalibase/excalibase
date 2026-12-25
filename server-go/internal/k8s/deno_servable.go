package k8s

import (
	"context"
	"fmt"
	"slices"
	"strconv"

	corev1 "k8s.io/api/core/v1"
	apiequality "k8s.io/apimachinery/pkg/api/equality"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// DenoRuntimeServable reports whether every pod that takes calls now already has what spec puts in force:
// the allowlist, the secret, the settings, the sandbox class, the hardening, the fence, no account token and
// an egress cap at least as tight. Image and size are not looked at: a call may run on the old ones while the
// new pod starts (EXC-1290).
func (c *Client) DenoRuntimeServable(ctx context.Context, namespace string, spec DenoRuntimeSpec) (bool, error) {
	pods, err := c.clientset.CoreV1().Pods(namespace).List(ctx, metav1.ListOptions{LabelSelector: "app=" + denoRuntimeName})
	if err != nil {
		return false, fmt.Errorf("list the runtime's pods: %w", err)
	}
	want := buildDenoDeployment(namespace, spec).Spec.Template
	serving := 0
	for i := range pods.Items {
		pod := &pods.Items[i]
		if !takesCalls(pod) {
			continue
		}
		if !inForce(pod, &want) {
			return false, nil
		}
		serving++
	}
	return serving > 0, nil
}

func takesCalls(pod *corev1.Pod) bool {
	return pod.DeletionTimestamp == nil && slices.ContainsFunc(pod.Status.Conditions, func(c corev1.PodCondition) bool {
		return c.Type == corev1.PodReady && c.Status == corev1.ConditionTrue
	})
}

func inForce(pod *corev1.Pod, want *corev1.PodTemplateSpec) bool {
	for _, annotation := range []string{egressHashAnnotation, denoRuntimeSecretHashAnnotation} {
		if pod.Annotations[annotation] != want.Annotations[annotation] {
			return false
		}
	}
	if !capInForce(pod.Annotations[egressBandwidthAnnotation], want.Annotations[egressBandwidthAnnotation]) ||
		!tokenInForce(pod.Spec.AutomountServiceAccountToken, want.Spec.AutomountServiceAccountToken) {
		return false
	}
	class := pod.Spec.RuntimeClassName
	if class == nil || *class != *want.Spec.RuntimeClassName || len(pod.Spec.Containers) == 0 {
		return false
	}
	return containerInForce(pod.Spec.Containers[0], want.Spec.Containers[0]) && fenceInForce(pod, want)
}

// capInForce: a pod may be capped tighter than wanted, never looser. An empty wanted value is no cap.
func capInForce(got, want string) bool {
	if want == "" {
		return true
	}
	wanted, wantErr := strconv.ParseInt(want, 10, 64)
	capped, gotErr := strconv.ParseInt(got, 10, 64)
	return wantErr == nil && gotErr == nil && capped > 0 && capped <= wanted
}

// tokenInForce: where no service account token is wanted, the pod must say so; left out means mounted.
func tokenInForce(got, want *bool) bool {
	if want == nil || *want {
		return true
	}
	return got != nil && !*got
}

func containerInForce(got, want corev1.Container) bool {
	if !apiequality.Semantic.DeepEqual(got.SecurityContext, want.SecurityContext) {
		return false
	}
	for _, env := range want.Env {
		if !slices.ContainsFunc(got.Env, func(e corev1.EnvVar) bool { return apiequality.Semantic.DeepEqual(e, env) }) {
			return false
		}
	}
	return true
}

func fenceInForce(pod *corev1.Pod, want *corev1.PodTemplateSpec) bool {
	named := func(c corev1.Container) bool { return c.Name == denoFenceContainerName }
	got, wanted := slices.IndexFunc(pod.Spec.InitContainers, named), slices.IndexFunc(want.Spec.InitContainers, named)
	if wanted < 0 {
		return true
	}
	if got < 0 {
		return false
	}
	fence, rule := pod.Spec.InitContainers[got], want.Spec.InitContainers[wanted]
	return slices.Equal(fence.Command, rule.Command) && apiequality.Semantic.DeepEqual(fence.SecurityContext, rule.SecurityContext)
}
