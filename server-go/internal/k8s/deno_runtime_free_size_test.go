package k8s

import (
	"context"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// EXC-1318: a function that calls another function of its project needs a worker place for each. Under gVisor the
// runtime reads its own size as 108-114 MiB before the first call, and budgets 24 MiB a worker
// (deno-server/runtime/worker_budget.ts), so the Free limit has to hold three places above that.
func TestTheFreeRuntimeHasRoomForThreeWorkersUnderGVisor(t *testing.T) {
	const baselineUnderGVisor, perWorker, margin = int64(114 << 20), int64(24 << 20), int64(4 << 20)
	_, limit := DenoTierLimits(tierFree)
	if spare := limit - baselineUnderGVisor - 3*perWorker; spare < margin {
		t.Fatalf("free limit %d MiB leaves %d MiB beside three workers, want at least %d", limit>>20, spare>>20, margin>>20)
	}
}

// A Free runtime made at 128Mi takes the new limit at the next ensure (a deploy, or the reconcile at start), once,
// and the server reserves no more for it than before.
func TestEnsureDenoRuntime_AFreeRuntimeMadeAt128MiTakesTheNewLimitOnce(t *testing.T) {
	c := newFakeClient()
	old := buildDenoDeployment(egressNS, DenoRuntimeSpec{Image: egressImage, RuntimeSecret: "s", Tier: tierFree})
	old.Spec.Template.Spec.Containers[0].Resources.Limits[corev1.ResourceMemory] = resource.MustParse("128Mi")
	createDeployment(t, c, old)
	ensureOfTier(t, c, tierFree)
	ensureOfTier(t, c, tierFree)
	got := denoDeployment(t, c).Spec.Template.Spec.Containers[0].Resources
	if limit := quantity(got.Limits, corev1.ResourceMemory); limit != "192Mi" {
		t.Fatalf("memory limit = %s, want 192Mi", limit)
	}
	if request := quantity(got.Requests, corev1.ResourceMemory); request != "64Mi" {
		t.Fatalf("memory request = %s, want 64Mi", request)
	}
	if n := countActions(c, "update", "deployments"); n != 1 {
		t.Fatalf("want one deployment update, got %d", n)
	}
}

func createDeployment(t *testing.T, c *Client, dep *appsv1.Deployment) {
	t.Helper()
	if _, err := c.clientset.AppsV1().Deployments(egressNS).Create(context.Background(), dep, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
}
