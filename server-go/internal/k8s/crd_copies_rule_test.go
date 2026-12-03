package k8s

import (
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

func clusterWith(t *testing.T, copies int, ready int64, durability string) *unstructured.Unstructured {
	t.Helper()
	opts := clusterOpts("dst", "org-dst")
	opts.Tier = planWithCopies(copies)
	cluster := withReadyInstances(BuildPostgreSQLCluster(opts), ready)
	if durability == "" {
		return cluster
	}
	sync, _, _ := unstructured.NestedMap(cluster.Object, "spec", "postgresql", "synchronous")
	sync["dataDurability"] = durability
	_ = unstructured.SetNestedMap(cluster.Object, sync, "spec", "postgresql", "synchronous")
	return cluster
}

// A settled three-copy cluster with a standby down keeps the rule the owner chose
// (EXC-532): a spec rebuild during an outage never lowers the guarantee.
func TestARebuildNeverLowersARequiredRuleOfTheSameCopies(t *testing.T) {
	cluster := clusterWith(t, 3, 2, "required")
	if got := durabilityOf(t, WithTier(cluster, planWithCopies(3), "5Gi")); got != "required" {
		t.Errorf("WithTier lowered required to %q with a standby down", got)
	}
	if got := durabilityOf(t, WithCopies(cluster, 3)); got != "required" {
		t.Errorf("WithCopies lowered required to %q with a standby down", got)
	}
}

// Growing is where preferred starts, from whatever the cluster had.
func TestGrowingStartsPreferredEvenFromARequiredRule(t *testing.T) {
	cluster := clusterWith(t, 2, 2, "required")
	if got := durabilityOf(t, WithCopies(cluster, 3)); got != "preferred" {
		t.Errorf("growing from 2 to 3 gave %q, want preferred until the third copy is ready", got)
	}
}

// Status that still describes an older spec proves nothing about the new copies.
func staleStatus(t *testing.T) *unstructured.Unstructured {
	t.Helper()
	cluster := clusterWith(t, 3, 3, "preferred")
	_ = unstructured.SetNestedField(cluster.Object, int64(1), "status", "instances")
	return cluster
}

func TestRaiseSynchronousRule(t *testing.T) {
	cases := []struct {
		name      string
		cluster   *unstructured.Unstructured
		raised    bool
		wantAfter string
	}{
		{"three ready, preferred", clusterWith(t, 3, 3, "preferred"), true, "required"},
		{"two of three ready", clusterWith(t, 3, 2, "preferred"), false, "preferred"},
		{"already required", clusterWith(t, 3, 3, "required"), false, "required"},
		{"required is never lowered", clusterWith(t, 3, 1, "required"), false, "required"},
		{"two copies stay preferred", clusterWith(t, 2, 2, "preferred"), false, "preferred"},
		{"status still on the old spec", staleStatus(t), false, "preferred"},
		{"one copy has no rule", clusterWith(t, 1, 1, ""), false, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			out, raised := RaiseSynchronousRule(c.cluster)
			if raised != c.raised || durabilityOf(t, out) != c.wantAfter {
				t.Errorf("raised %v rule %q; want %v %q", raised, durabilityOf(t, out), c.raised, c.wantAfter)
			}
		})
	}
}
