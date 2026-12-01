package k8s

import (
	"testing"

	"github.com/excalibase/provisioning-poc/internal/config"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

func durabilityOf(t *testing.T, cluster *unstructured.Unstructured) string {
	t.Helper()
	sync, found := synchronousOf(t, cluster)
	if !found {
		return ""
	}
	if sync["method"] != "any" || sync["number"] != int64(1) {
		t.Fatalf("synchronous = %v, want any/1", sync)
	}
	durability, _ := sync["dataDurability"].(string)
	return durability
}

func withReadyInstances(cluster *unstructured.Unstructured, ready int64) *unstructured.Unstructured {
	out := cluster.DeepCopy()
	_ = unstructured.SetNestedField(out.Object, ready, "status", "readyInstances")
	return out
}

func planWithCopies(copies int) config.TierConfig {
	return config.TierConfig{Instances: copies, StorageSize: "5Gi", Memory: "512Mi", CPU: "0.5", StatementTimeout: "15s"}
}

// A new cluster has nothing to catch up, so its rule is final at creation.
func TestNewClusterGetsTheFinalReplicationRuleForItsCopies(t *testing.T) {
	want := map[int]string{1: "", 2: "preferred", 3: "required"}
	for copies, durability := range want {
		opts := clusterOpts("dst", "org-dst")
		opts.Tier = planWithCopies(copies)
		if got := durabilityOf(t, BuildPostgreSQLCluster(opts)); got != durability {
			t.Errorf("%d copies: durability %q, want %q", copies, got, durability)
		}
	}
}

// EXC-952: required with a standby that is still copying its data would stop
// every write, so growing keeps preferred until every copy is ready.
func TestGrowingKeepsPreferredUntilEveryCopyIsReady(t *testing.T) {
	single := withReadyInstances(freeCluster(t), 1)
	grown := WithTier(single, planWithCopies(3), "5Gi")
	if got := durabilityOf(t, grown); got != "preferred" {
		t.Fatalf("a joining standby: durability %q, want preferred", got)
	}
	joining := withReadyInstances(grown, 2)
	if got := durabilityOf(t, WithTier(joining, planWithCopies(3), "5Gi")); got != "preferred" {
		t.Errorf("2 of 3 ready, a rebuild must keep preferred, got %q", got)
	}
	settled := withReadyInstances(grown, 3)
	if got := durabilityOf(t, WithTier(settled, planWithCopies(3), "5Gi")); got != "required" {
		t.Errorf("3 of 3 ready: durability %q, want required", got)
	}
}

// The rule is a function of copies and ready instances, so a reconcile pass
// converges whatever step a crashed change stopped at.
func TestSynchronousRuleFollowsCopiesAndReadyInstances(t *testing.T) {
	cases := []struct {
		copies, ready int
		want          string
	}{
		{1, 1, ""}, {2, 1, "preferred"}, {2, 2, "preferred"}, {3, 2, "preferred"}, {3, 3, "required"}, {3, 0, "preferred"},
	}
	for _, c := range cases {
		if got := synchronousDurability(c.copies, c.ready); got != c.want {
			t.Errorf("copies %d ready %d: %q, want %q", c.copies, c.ready, got, c.want)
		}
	}
}

// Going down to one copy drops the rule in the same patch.
func TestShrinkingToOneCopyDropsTheSynchronousRule(t *testing.T) {
	three := withReadyInstances(WithTier(freeCluster(t), planWithCopies(3), "5Gi"), 3)
	down := WithTier(three, planWithCopies(1), "5Gi")
	if _, found := synchronousOf(t, down); found {
		t.Error("one copy kept a synchronous rule")
	}
}
