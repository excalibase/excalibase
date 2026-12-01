package k8s

import (
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
)

// switchStartupFailures is how many one-second startup checks may fail before the kubelet restarts the
// container: the longest deploy timeout (30 minutes), so a slow-booting app is never killed for being slow.
const switchStartupFailures = 1800

// useFastSwitchProbes is for an app with a disk, whose old copy has already stopped when the new one
// starts (EXC-917): with the stock readiness check (first at 5 s, then every 10 s) a new copy that is
// up after 2 s waits up to 13 s to be routed. A startup probe every second finds the moment the port
// opens, and readiness every two seconds, three failures to unready, keeps the Service honest after.
func useFastSwitchProbes(deployment *appsv1.Deployment) error {
	container := &deployment.Spec.Template.Spec.Containers[0]
	container.StartupProbe = &corev1.Probe{
		ProbeHandler:  container.ReadinessProbe.ProbeHandler,
		PeriodSeconds: 1, TimeoutSeconds: container.ReadinessProbe.TimeoutSeconds, FailureThreshold: switchStartupFailures,
	}
	// The drain sleep gives an ingress time to forget a pod that is about to stop. Here the old pod has to be
	// gone before the new one can start, so the sleep is ten seconds of nothing served: the pod is already out
	// of the Service when it begins (EXC-917, measured).
	container.Lifecycle = nil
	container.ReadinessProbe.InitialDelaySeconds = 0
	container.ReadinessProbe.PeriodSeconds = 2
	hash, err := appConfigHash(*container)
	if err != nil {
		return err
	}
	deployment.Spec.Template.Annotations[appConfigHashAnnotation] = hash
	return nil
}
