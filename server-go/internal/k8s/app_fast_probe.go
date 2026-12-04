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
// up after 2 s waits up to 13 s to be routed. A startup probe every second finds the moment the app first
// passes its health check, and readiness every two seconds, three failures to unready, keeps the Service honest after.
func useFastSwitchProbes(deployment *appsv1.Deployment) error {
	container := &deployment.Spec.Template.Spec.Containers[0]
	container.StartupProbe = &corev1.Probe{
		ProbeHandler:  container.ReadinessProbe.ProbeHandler,
		PeriodSeconds: 1, TimeoutSeconds: container.ReadinessProbe.TimeoutSeconds, FailureThreshold: switchStartupFailures,
	}
	// The stock drain sleep (ten seconds) lets an ingress forget a pod that is about to stop. Here the new
	// pod cannot start until the old one is gone, so in those seconds nothing is served (EXC-917, measured on
	// k3d): a short sleep keeps requests that were already on their way from failing.
	container.Lifecycle = switchLifecycle()
	container.ReadinessProbe.InitialDelaySeconds = 0
	container.ReadinessProbe.PeriodSeconds = 2
	hash, err := appConfigHash(*container)
	if err != nil {
		return err
	}
	deployment.Spec.Template.Annotations[appConfigHashAnnotation] = hash
	return nil
}

// switchDrainSeconds is the pause before a disk app's old pod stops: enough for the ingress to take the pod out.
const switchDrainSeconds = 3

func switchLifecycle() *corev1.Lifecycle {
	return &corev1.Lifecycle{PreStop: &corev1.LifecycleHandler{Sleep: &corev1.SleepAction{Seconds: switchDrainSeconds}}}
}
