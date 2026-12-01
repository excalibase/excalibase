package k8s

import (
	"context"
	"fmt"
	"strconv"

	appsv1 "k8s.io/api/apps/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/excalibase/provisioning-poc/internal/config"
)

// egressBandwidthAnnotation is the pod annotation the CNI's bandwidth manager
// reads (Cilium with bandwidthManager.enabled). The value is bits per second.
const egressBandwidthAnnotation = "kubernetes.io/egress-bandwidth"

// EgressBandwidthAnnotation is the annotation's name, for a runtime that reads it back.
const EgressBandwidthAnnotation = egressBandwidthAnnotation

// limitEgress caps what the app's pods send out: it goes on the pod template,
// where the CNI reads it when the pod is created, so it takes hold on the
// rollout of the next deploy and never touches a running pod.
func limitEgress(deployment *appsv1.Deployment, limits config.PlanLimits) {
	if limits.EgressBitsPerSecond <= 0 {
		return
	}
	deployment.Spec.Template.Annotations[egressBandwidthAnnotation] = strconv.FormatInt(limits.EgressBitsPerSecond, 10)
}

// limitDenoEgress sets, or clears, the cap on the function runtime's pod template.
func limitDenoEgress(dep *appsv1.Deployment, spec DenoRuntimeSpec) {
	if dep.Spec.Template.Annotations == nil {
		dep.Spec.Template.Annotations = map[string]string{}
	}
	if spec.EgressBitsPerSecond <= 0 {
		delete(dep.Spec.Template.Annotations, egressBandwidthAnnotation)
		return
	}
	dep.Spec.Template.Annotations[egressBandwidthAnnotation] = strconv.FormatInt(spec.EgressBitsPerSecond, 10)
}

// ApplyFunctionRuntimeCap brings a live function runtime to its plan's egress cap (EXC-899) and says
// whether it changed anything. It touches only the cap on the pod template, which rolls the pod once;
// a project with no runtime is left without one, so nothing is created to be capped.
func (c *Client) ApplyFunctionRuntimeCap(ctx context.Context, namespace string, bitsPerSecond int64) (bool, error) {
	deployments := c.clientset.AppsV1().Deployments(namespace)
	existing, err := deployments.Get(ctx, denoRuntimeName, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read the function runtime to cap it: %w", err)
	}
	patched := existing.DeepCopy()
	limitDenoEgress(patched, DenoRuntimeSpec{EgressBitsPerSecond: bitsPerSecond})
	if patched.Spec.Template.Annotations[egressBandwidthAnnotation] == existing.Spec.Template.Annotations[egressBandwidthAnnotation] {
		return false, nil
	}
	if _, err := deployments.Update(ctx, patched, metav1.UpdateOptions{}); err != nil {
		return false, fmt.Errorf("cap the function runtime: %w", err)
	}
	return true, nil
}
