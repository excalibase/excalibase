package k8s

import (
	"context"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const (
	tierStandard = "STANDARD"
	tierFree     = "FREE"
)

func createDenoOfTier(t *testing.T, c *Client, tier string) {
	t.Helper()
	old := buildDenoDeployment(egressNS, DenoRuntimeSpec{Image: egressImage, RuntimeSecret: "s", Tier: tier})
	if _, err := c.clientset.AppsV1().Deployments(egressNS).Create(context.Background(), old, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
}

func ensureOfTier(t *testing.T, c *Client, tier string) {
	t.Helper()
	spec := DenoRuntimeSpec{Image: egressImage, RuntimeSecret: "s", Tier: tier}
	if err := c.EnsureDenoRuntime(context.Background(), egressNS, spec); err != nil {
		t.Fatal(err)
	}
}

func quantity(list corev1.ResourceList, name corev1.ResourceName) string {
	q := list[name]
	return q.String()
}

// A runtime made under the Free size keeps it after the project moves to Standard unless the next
// deploy or startup reconcile applies the new size, as it applies the tolerations.
func TestEnsureDenoRuntime_ExistingRuntimeTakesTheCurrentTiersResources(t *testing.T) {
	c := newFakeClient()
	createDenoOfTier(t, c, tierFree)
	ensureOfTier(t, c, tierStandard)
	got := denoDeployment(t, c).Spec.Template.Spec.Containers[0].Resources
	want := denoResourceRequirements(tierStandard)
	for _, name := range []corev1.ResourceName{corev1.ResourceCPU, corev1.ResourceMemory} {
		if quantity(got.Requests, name) != quantity(want.Requests, name) || quantity(got.Limits, name) != quantity(want.Limits, name) {
			t.Fatalf("%s requests/limits = %s/%s, want %s/%s", name, quantity(got.Requests, name), quantity(got.Limits, name),
				quantity(want.Requests, name), quantity(want.Limits, name))
		}
	}
	if n := countActions(c, "update", "deployments"); n != 1 {
		t.Fatalf("want one deployment update, got %d", n)
	}
}

// Control: a runtime already at its tier's size is not updated, so the change above is caused by the size alone.
func TestEnsureDenoRuntime_ResourcesNoopWhenTheTierIsUnchanged(t *testing.T) {
	c := newFakeClient()
	createDenoOfTier(t, c, tierStandard)
	ensureOfTier(t, c, tierStandard)
	if n := countActions(c, "update", "deployments"); n != 0 {
		t.Fatalf("an up-to-date runtime must not be updated, got %d updates", n)
	}
}

// Moving down applies too, and the other container settings the update keeps are not lost.
func TestEnsureDenoRuntime_ResourcesShrinkWithTheTierAndKeepTheRest(t *testing.T) {
	c := newFakeClient()
	createDenoOfTier(t, c, tierStandard)
	ensureOfTier(t, c, tierFree)
	dep := denoDeployment(t, c)
	if got := quantity(dep.Spec.Template.Spec.Containers[0].Resources.Limits, corev1.ResourceMemory); got != "128Mi" {
		t.Fatalf("memory limit = %s, want the Free 128Mi", got)
	}
	if dep.Spec.Template.Spec.Containers[0].Image != egressImage || len(dep.Spec.Template.Spec.InitContainers) != 1 {
		t.Fatalf("the image and the fence stay: %+v", dep.Spec.Template.Spec)
	}
}

// Only the runtime container's size differs (the fence is already the tier's): that alone updates it.
func TestEnsureDenoRuntime_AResizedContainerAloneIsReconciled(t *testing.T) {
	c := newFakeClient()
	old := buildDenoDeployment(egressNS, DenoRuntimeSpec{Image: egressImage, RuntimeSecret: "s", Tier: tierStandard})
	old.Spec.Template.Spec.Containers[0].Resources = denoResourceRequirements(tierFree)
	if _, err := c.clientset.AppsV1().Deployments(egressNS).Create(context.Background(), old, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	ensureOfTier(t, c, tierStandard)
	if got := quantity(denoDeployment(t, c).Spec.Template.Spec.Containers[0].Resources.Limits, corev1.ResourceCPU); got != "500m" {
		t.Fatalf("cpu limit = %s, want the Standard 500m", got)
	}
}
