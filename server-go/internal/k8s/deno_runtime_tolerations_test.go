package k8s

import (
	"context"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const nodeFailureSecondsWanted = 30

func tolerationSeconds(dep *appsv1.Deployment, key string) (int64, bool) {
	for _, t := range dep.Spec.Template.Spec.Tolerations {
		if t.Key == key && t.TolerationSeconds != nil {
			return *t.TolerationSeconds, true
		}
	}
	return 0, false
}

func createDenoWithTolerations(t *testing.T, c *Client, tolerations []corev1.Toleration) {
	t.Helper()
	old := buildDenoDeployment(egressNS, DenoRuntimeSpec{Image: egressImage, RuntimeSecret: "s"})
	old.Spec.Template.Spec.Tolerations = tolerations
	if _, err := c.clientset.AppsV1().Deployments(egressNS).Create(context.Background(), old, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
}

func ensureWithSpec(t *testing.T, c *Client) {
	t.Helper()
	spec := DenoRuntimeSpec{Image: egressImage, RuntimeSecret: "s"}
	if err := c.EnsureDenoRuntime(context.Background(), egressNS, spec); err != nil {
		t.Fatal(err)
	}
}

func staleToleration(key string, seconds int64) corev1.Toleration {
	return corev1.Toleration{Key: key, Operator: corev1.TolerationOpExists, Effect: corev1.TaintEffectNoExecute, TolerationSeconds: &seconds}
}

// A runtime made before the node-failure setting existed has no tolerations; the next
// deploy or startup reconcile must give it the configured ones, as an app redeploy does.
func TestEnsureDenoRuntime_ExistingRuntimeGetsNodeFailureTolerations(t *testing.T) {
	c := newFakeClient().WithNodeFailureToleration(nodeFailureSecondsWanted)
	createDenoWithTolerations(t, c, nil)
	ensureWithSpec(t, c)
	dep := denoDeployment(t, c)
	for _, key := range []string{corev1.TaintNodeNotReady, corev1.TaintNodeUnreachable} {
		if got, ok := tolerationSeconds(dep, key); !ok || got != nodeFailureSecondsWanted {
			t.Fatalf("%s toleration = %d (present %v), want %d", key, got, ok, nodeFailureSecondsWanted)
		}
	}
	if n := countActions(c, "update", "deployments"); n != 1 {
		t.Fatalf("want one deployment update, got %d", n)
	}
}

// The old 300 s value moves to the configured one; a toleration that is not ours stays.
func TestEnsureDenoRuntime_StaleNodeFailureTolerationIsReplacedAndOthersKept(t *testing.T) {
	c := newFakeClient().WithNodeFailureToleration(nodeFailureSecondsWanted)
	other := corev1.Toleration{Key: "dedicated", Operator: corev1.TolerationOpExists, Effect: corev1.TaintEffectNoSchedule}
	createDenoWithTolerations(t, c, []corev1.Toleration{
		staleToleration(corev1.TaintNodeNotReady, 300), staleToleration(corev1.TaintNodeUnreachable, 300), other,
	})
	ensureWithSpec(t, c)
	dep := denoDeployment(t, c)
	if got, _ := tolerationSeconds(dep, corev1.TaintNodeNotReady); got != nodeFailureSecondsWanted {
		t.Fatalf("not-ready toleration = %d, want %d", got, nodeFailureSecondsWanted)
	}
	if len(dep.Spec.Template.Spec.Tolerations) != 3 {
		t.Fatalf("want the two node-failure tolerations and the unrelated one, got %v", dep.Spec.Template.Spec.Tolerations)
	}
	kept := false
	for _, tol := range dep.Spec.Template.Spec.Tolerations {
		kept = kept || tol.Key == "dedicated"
	}
	if !kept {
		t.Fatalf("the unrelated toleration was dropped: %v", dep.Spec.Template.Spec.Tolerations)
	}
}

// Control: a runtime that already has them is not touched, and a client with the setting
// off leaves an old runtime's tolerations alone (zero keeps the cluster default).
func TestEnsureDenoRuntime_NodeFailureTolerationsNoopWhenCurrentOrOff(t *testing.T) {
	on := newFakeClient().WithNodeFailureToleration(nodeFailureSecondsWanted)
	for i := 0; i < 2; i++ {
		ensureWithSpec(t, on)
	}
	if n := countActions(on, "update", "deployments"); n != 0 {
		t.Fatalf("an up-to-date runtime must not be updated, got %d updates", n)
	}
	off := newFakeClient()
	createDenoWithTolerations(t, off, nil)
	ensureWithSpec(t, off)
	if n := countActions(off, "update", "deployments"); n != 0 {
		t.Fatalf("with the setting off the runtime must not be updated, got %d updates", n)
	}
}
