package k8s

import (
	"strconv"

	appsv1 "k8s.io/api/apps/v1"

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
