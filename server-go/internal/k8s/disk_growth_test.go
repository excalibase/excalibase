package k8s

import (
	"context"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
)

func claimWith(name, cluster string, condition corev1.PersistentVolumeClaimConditionType, status corev1.ConditionStatus) *corev1.PersistentVolumeClaim {
	return &corev1.PersistentVolumeClaim{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "ns", Labels: map[string]string{"cnpg.io/cluster": cluster}},
		Status:     corev1.PersistentVolumeClaimStatus{Conditions: []corev1.PersistentVolumeClaimCondition{{Type: condition, Status: status}}},
	}
}

func TestDiskGrowthFailed(t *testing.T) {
	cases := map[string]struct {
		condition corev1.PersistentVolumeClaimConditionType
		status    corev1.ConditionStatus
		cluster   string
		want      bool
	}{
		"the server could not grow it":   {"NodeResizeError", corev1.ConditionTrue, "pg", true},
		"the driver could not grow it":   {"ControllerResizeError", corev1.ConditionTrue, "pg", true},
		"a growth still under way":       {"FileSystemResizePending", corev1.ConditionTrue, "pg", false},
		"a failure that cleared":         {"NodeResizeError", corev1.ConditionFalse, "pg", false},
		"another database in the server": {"NodeResizeError", corev1.ConditionTrue, "other", false},
	}
	for name, c := range cases {
		client := &Client{clientset: fake.NewClientset(claimWith("data", c.cluster, c.condition, c.status))}
		got, err := client.DiskGrowthFailed(context.Background(), "ns", "cnpg.io/cluster=pg")
		if err != nil || got != c.want {
			t.Errorf("%s: %v, %v; want %v", name, got, err, c.want)
		}
	}
}
