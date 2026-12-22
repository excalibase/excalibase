package k8s

import (
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/config"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

func TestPlanChangeRestarts(t *testing.T) {
	small := config.TierConfig{Instances: 1, StorageSize: "5Gi", Memory: "512Mi", CPU: "0.5"}
	base := WithTier(smartShutdownCluster(false), small, "5Gi")
	bigger := small
	bigger.Memory, bigger.CPU = "4Gi", "2"
	respelled := base.DeepCopy()
	_ = unstructured.SetNestedField(respelled.Object, "500m", "spec", "resources", "limits", "cpu")
	_ = unstructured.SetNestedField(respelled.Object, "500m", "spec", "resources", "requests", "cpu")
	three := base.DeepCopy()
	_ = unstructured.SetNestedField(three.Object, int64(3), "spec", "instances")

	cases := []struct {
		name string
		from *unstructured.Unstructured
		to   *unstructured.Unstructured
		want bool
	}{
		{"same plan", base, WithTier(base, small, "5Gi"), false},
		{"only the disk grows", base, WithTier(base, small, "10Gi"), false},
		{"the same CPU spelled another way", respelled, WithTier(respelled, small, "5Gi"), false},
		{"more CPU and memory on one copy", base, WithTier(base, bigger, "5Gi"), true},
		{"three copies switch over", three, WithTier(three, bigger, "5Gi"), false},
	}
	for _, tc := range cases {
		if got := PlanChangeRestarts(tc.from, tc.to); got != tc.want {
			t.Errorf("%s: PlanChangeRestarts = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestPlanChangeNoteRoundTrips(t *testing.T) {
	cluster := smartShutdownCluster(false)
	at := time.Date(2026, 12, 23, 2, 0, 0, 0, time.UTC)
	noted := WithPlanChange(cluster, &PlanChange{ProjectID: "p1", Tier: "STANDARD", At: at})
	got, ok := ReadPlanChange(noted)
	if !ok || got.ProjectID != "p1" || got.Tier != "STANDARD" || !got.At.Equal(at) || got.Missed {
		t.Errorf("read back %+v %v", got, ok)
	}
	if _, ok := ReadPlanChange(cluster); ok {
		t.Error("the input was mutated")
	}
	if _, ok := ReadPlanChange(WithPlanChange(noted, nil)); ok {
		t.Error("nil must remove the note")
	}
}
