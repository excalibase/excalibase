package k8s

import (
	"context"
	"testing"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"
)

// keysAndSeconds reads a toleration list into key -> seconds.
func keysAndSeconds(t *testing.T, tolerations []corev1.Toleration) map[string]int64 {
	t.Helper()
	got := map[string]int64{}
	for _, toleration := range tolerations {
		if toleration.TolerationSeconds == nil {
			t.Errorf("toleration %s has no seconds", toleration.Key)
			continue
		}
		got[toleration.Key] = *toleration.TolerationSeconds
	}
	return got
}

func wantBoth(t *testing.T, what string, got map[string]int64, seconds int64) {
	t.Helper()
	for _, key := range []string{corev1.TaintNodeNotReady, corev1.TaintNodeUnreachable} {
		if got[key] != seconds {
			t.Errorf("%s: %s toleration = %d, want %d (all: %v)", what, key, got[key], seconds, got)
		}
	}
}

func TestDenoRuntimeLeavesADeadNodeAfterTheConfiguredSeconds(t *testing.T) {
	for seconds, want := range map[int]int{30: 2, 0: 0} {
		c := newFakeClient().WithNodeFailureToleration(seconds)
		if err := c.EnsureDenoRuntime(context.Background(), "proj-deno-tol", DenoRuntimeSpec{Image: egressImage, Tier: "STANDARD"}); err != nil {
			t.Fatal(err)
		}
		dep, err := c.clientset.AppsV1().Deployments("proj-deno-tol").Get(context.Background(), denoRuntimeName, metav1.GetOptions{})
		if err != nil {
			t.Fatal(err)
		}
		got := keysAndSeconds(t, dep.Spec.Template.Spec.Tolerations)
		if len(got) != want {
			t.Errorf("%ds: %d tolerations, want %d", seconds, len(got), want)
		}
		if seconds > 0 {
			wantBoth(t, "deno runtime", got, int64(seconds))
		}
	}
}

func TestBuildJobsLeaveADeadNodeAfterTheConfiguredSeconds(t *testing.T) {
	clientset := fake.NewSimpleClientset()
	c := NewClientFromInterfaces(clientset, dynamicfake.NewSimpleDynamicClient(runtime.NewScheme())).WithNodeFailureToleration(30)
	jobs := &buildJobs{client: c, namespace: "builds"}
	job := &batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: "site-build-1", Namespace: "builds"}}
	_ = jobs.create(context.Background(), "1", job, nil)
	created, err := clientset.BatchV1().Jobs("builds").Get(context.Background(), "site-build-1", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	wantBoth(t, "build job", keysAndSeconds(t, created.Spec.Template.Spec.Tolerations), 30)
}

func clusterObject() *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "postgresql.cnpg.io/v1", "kind": "Cluster",
		"metadata": map[string]any{"name": "db", "namespace": testNS},
		"spec":     map[string]any{"instances": int64(3), "affinity": map[string]any{"podAntiAffinityType": "required"}},
	}}
}

func tolerationsOf(t *testing.T, obj *unstructured.Unstructured) map[string]int64 {
	t.Helper()
	list, _, _ := unstructured.NestedSlice(obj.Object, "spec", "affinity", "tolerations")
	got := map[string]int64{}
	for _, item := range list {
		entry := item.(map[string]any)
		seconds, _ := entry["tolerationSeconds"].(int64)
		got[entry["key"].(string)] = seconds
		if entry["effect"] != "NoExecute" || entry["operator"] != "Exists" {
			t.Errorf("toleration %v is not an NoExecute/Exists one", entry)
		}
	}
	return got
}

func TestDatabaseClustersLeaveADeadNodeAfterTheConfiguredSeconds(t *testing.T) {
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(),
		map[schema.GroupVersionResource]string{CNPGClusterGVR: "ClusterList"})
	c := NewClientFromInterfaces(fake.NewSimpleClientset(), dyn).WithNodeFailureToleration(30)
	ctx := context.Background()
	original := clusterObject()
	if err := c.ApplyCRD(ctx, CNPGClusterGVR, testNS, original); err != nil {
		t.Fatal(err)
	}
	stored, err := c.GetCRD(ctx, CNPGClusterGVR, testNS, "db")
	if err != nil {
		t.Fatal(err)
	}
	wantBoth(t, "created cluster", tolerationsOf(t, stored), 30)
	if affinity, _, _ := unstructured.NestedString(stored.Object, "spec", "affinity", "podAntiAffinityType"); affinity != "required" {
		t.Errorf("the cluster's own affinity was lost: %q", affinity)
	}
	if _, found, _ := unstructured.NestedSlice(original.Object, "spec", "affinity", "tolerations"); found {
		t.Error("ApplyCRD changed the object it was given")
	}
	// A cluster made before this setting gets it on its next update, and a changed value replaces the old one.
	stored.Object["spec"].(map[string]any)["instances"] = int64(2)
	changed := c.WithNodeFailureToleration(45)
	if err := changed.UpdateCRD(ctx, CNPGClusterGVR, testNS, stored); err != nil {
		t.Fatal(err)
	}
	updated, _ := c.GetCRD(ctx, CNPGClusterGVR, testNS, "db")
	wantBoth(t, "updated cluster", tolerationsOf(t, updated), 45)
	if len(tolerationsOf(t, updated)) != 2 {
		t.Errorf("a changed value left duplicates: %v", tolerationsOf(t, updated))
	}
}

func TestOtherCRDsAndASettingOffAreLeftAlone(t *testing.T) {
	gvr := schema.GroupVersionResource{Group: "test.io", Version: "v1", Resource: "widgets"}
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{gvr: "WidgetList", CNPGClusterGVR: "ClusterList"})
	on := NewClientFromInterfaces(fake.NewSimpleClientset(), dyn).WithNodeFailureToleration(30)
	if err := on.ApplyCRD(context.Background(), gvr, testNS, widget("", "1Gi")); err != nil {
		t.Fatal(err)
	}
	other, _ := on.GetCRD(context.Background(), gvr, testNS, "w")
	if _, found, _ := unstructured.NestedMap(other.Object, "spec", "affinity"); found {
		t.Error("a non-database resource got an affinity")
	}
	off := NewClientFromInterfaces(fake.NewSimpleClientset(), dyn)
	if err := off.ApplyCRD(context.Background(), CNPGClusterGVR, testNS, clusterObject()); err != nil {
		t.Fatal(err)
	}
	stored, _ := off.GetCRD(context.Background(), CNPGClusterGVR, testNS, "db")
	if got := tolerationsOf(t, stored); len(got) != 0 {
		t.Errorf("the setting is off but tolerations were added: %v", got)
	}
}
