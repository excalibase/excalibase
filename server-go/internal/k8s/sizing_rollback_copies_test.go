package k8s

import (
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// rollbackCluster is a cluster at copies instances, ready of them up, holding the given rule.
func rollbackCluster(t *testing.T, copies int, ready int64, durability string) *unstructured.Unstructured {
	t.Helper()
	opts := clusterOpts("dst", "org-dst")
	opts.Tier = planWithCopies(copies)
	cluster := withReadyInstances(BuildPostgreSQLCluster(opts), ready)
	if durability != "" {
		_ = unstructured.SetNestedMap(cluster.Object, map[string]interface{}{"method": "any", "number": int64(1), "dataDurability": durability}, "spec", "postgresql", "synchronous")
	}
	return cluster
}

// A rollback of a failed change restores the sizing it had, with the replication
// rule derived for that count and the instances ready now, never a stale copy.
func TestWithSizingOfDerivesTheRuleForTheRestoredCopies(t *testing.T) {
	cases := []struct {
		name              string
		previous, current *unstructured.Unstructured
		wantAfter         string
		wantInstances     int64
	}{
		{"back to one copy drops the rule", rollbackCluster(t, 1, 1, ""), rollbackCluster(t, 3, 3, "required"), "", 1},
		{"back to three from one copy waits for the copies: preferred", rollbackCluster(t, 3, 3, "required"), rollbackCluster(t, 1, 1, ""), "preferred", 3},
		{"back to three with a copy down waits for it: preferred", rollbackCluster(t, 3, 3, "required"), rollbackCluster(t, 3, 2, "preferred"), "preferred", 3},
		{"a settled required rule survives a standby being down", rollbackCluster(t, 3, 3, "required"), rollbackCluster(t, 3, 2, "required"), "required", 3},
		{"back to two is preferred", rollbackCluster(t, 2, 2, "preferred"), rollbackCluster(t, 3, 3, "required"), "preferred", 2},
	}
	for _, c := range cases {
		got := WithSizingOf(c.current, c.previous)
		instances, _, _ := unstructured.NestedInt64(got.Object, "spec", "instances")
		if durabilityOf(t, got) != c.wantAfter || instances != c.wantInstances {
			t.Errorf("%s: rule %q instances %d; want %q %d", c.name, durabilityOf(t, got), instances, c.wantAfter, c.wantInstances)
		}
	}
}

func TestWithCopiesSetsTheCountTheSpreadAndTheRule(t *testing.T) {
	grown := WithCopies(rollbackCluster(t, 1, 1, ""), 3)
	instances, _, _ := unstructured.NestedInt64(grown.Object, "spec", "instances")
	_, hasAffinity, _ := unstructured.NestedMap(grown.Object, "spec", "affinity")
	if instances != 3 || !hasAffinity || durabilityOf(t, grown) != "preferred" {
		t.Errorf("grown: instances %d affinity %v rule %q; want 3, true, preferred", instances, hasAffinity, durabilityOf(t, grown))
	}
	shrunk := WithCopies(rollbackCluster(t, 3, 3, "required"), 1)
	instances, _, _ = unstructured.NestedInt64(shrunk.Object, "spec", "instances")
	_, hasAffinity, _ = unstructured.NestedMap(shrunk.Object, "spec", "affinity")
	if instances != 1 || hasAffinity || durabilityOf(t, shrunk) != "" {
		t.Errorf("shrunk: instances %d affinity %v rule %q; want 1, false, none", instances, hasAffinity, durabilityOf(t, shrunk))
	}
}
