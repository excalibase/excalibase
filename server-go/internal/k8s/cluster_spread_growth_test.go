package k8s

import (
	"reflect"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// EXC-1025: the operator replaces a running primary whenever its pod changes, so
// growing must not change any pod-relevant field of a cluster made by this code.
// The one-per-node rule is therefore there from the first copy.
func TestSingleInstanceClusterAlreadyRequiresOneInstancePerNode(t *testing.T) {
	affinity, found, _ := unstructured.NestedMap(BuildPostgreSQLCluster(clusterOpts("dst", "org-dst")).Object, "spec", "affinity")
	if !found {
		t.Fatal("a one-copy cluster must carry the one-per-node rule so growing never changes the primary's pod")
	}
	if affinity["enablePodAntiAffinity"] != true || affinity["podAntiAffinityType"] != "required" || affinity["topologyKey"] != "kubernetes.io/hostname" {
		t.Errorf("the rule must stay required on separate hosts, got %v", affinity)
	}
}

// podFields are what the operator compares to decide a running pod must be replaced.
func podFields(cluster *unstructured.Unstructured) map[string]interface{} {
	out := map[string]interface{}{}
	for _, field := range []string{"affinity", "resources", "imageName", "storage", "env", "topologySpreadConstraints", "tolerations"} {
		if value, found, _ := unstructured.NestedFieldCopy(cluster.Object, "spec", field); found {
			out[field] = value
		}
	}
	return out
}

func TestGrowingANewClusterChangesNoPodField(t *testing.T) {
	one := rollbackCluster(t, 1, 1, "")
	for _, copies := range []int{2, 3} {
		grown := WithCopies(one, copies)
		if !reflect.DeepEqual(podFields(one), podFields(grown)) {
			t.Errorf("growing to %d changed the primary's pod: %v -> %v", copies, podFields(one), podFields(grown))
		}
	}
}

func TestShrinkingKeepsTheSpreadRule(t *testing.T) {
	shrunk := WithCopies(rollbackCluster(t, 3, 3, "required"), 1)
	if _, found, _ := unstructured.NestedMap(shrunk.Object, "spec", "affinity"); !found {
		t.Error("shrinking to one copy dropped the rule, so the next growth would replace the primary")
	}
}

func TestGrowingKeepsTheNodeFailureTolerations(t *testing.T) {
	one := rollbackCluster(t, 1, 1, "")
	tolerations := []interface{}{map[string]interface{}{"key": "node.kubernetes.io/not-ready", "effect": "NoExecute"}}
	_ = unstructured.SetNestedSlice(one.Object, tolerations, "spec", "affinity", "tolerations")
	grown := WithCopies(one, 3)
	if got, _, _ := unstructured.NestedSlice(grown.Object, "spec", "affinity", "tolerations"); !reflect.DeepEqual(got, tolerations) {
		t.Errorf("growing dropped the cluster's tolerations: %v", got)
	}
}

// A cluster made before the rule was set at the first copy gets it when it grows, which
// replaces its primary once: Studio has to say so for those and only those.
func TestSpreadFromTheFirstCopy(t *testing.T) {
	legacy := rollbackCluster(t, 1, 1, "")
	unstructured.RemoveNestedField(legacy.Object, "spec", "affinity")
	onlyTolerations := legacy.DeepCopy()
	_ = unstructured.SetNestedSlice(onlyTolerations.Object, []interface{}{map[string]interface{}{"key": "k"}}, "spec", "affinity", "tolerations")
	preferred := rollbackCluster(t, 1, 1, "")
	_ = unstructured.SetNestedField(preferred.Object, "preferred", "spec", "affinity", "podAntiAffinityType")
	cases := map[string]struct {
		cluster *unstructured.Unstructured
		want    bool
	}{
		"new one-copy cluster":      {rollbackCluster(t, 1, 1, ""), true},
		"three copies":              {rollbackCluster(t, 3, 3, "required"), true},
		"legacy one-copy cluster":   {legacy, false},
		"legacy with tolerations":   {onlyTolerations, false},
		"preferred is not the rule": {preferred, false},
		"no spec":                   {&unstructured.Unstructured{Object: map[string]interface{}{}}, false},
	}
	for name, c := range cases {
		if got := SpreadsFromTheFirstCopy(c.cluster); got != c.want {
			t.Errorf("%s: %v, want %v", name, got, c.want)
		}
	}
}
