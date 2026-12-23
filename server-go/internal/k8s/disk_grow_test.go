package k8s

import (
	"context"
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/kubernetes/fake"
)

func diskClaim(name, cluster, size string) *corev1.PersistentVolumeClaim {
	return &corev1.PersistentVolumeClaim{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "ns", Labels: map[string]string{"cnpg.io/cluster": cluster}},
		Spec: corev1.PersistentVolumeClaimSpec{Resources: corev1.VolumeResourceRequirements{
			Requests: corev1.ResourceList{corev1.ResourceStorage: resource.MustParse(size)},
		}},
	}
}

func TestGrowClusterVolumesGrowsOnlyThatClustersSmallerClaims(t *testing.T) {
	clientset := fake.NewSimpleClientset(diskClaim("db-1", "db", "5Gi"), diskClaim("db-2", "db", "9Gi"), diskClaim("other-1", "other", "5Gi"))
	client := NewClientFromInterfaces(clientset, nil)
	if err := client.GrowClusterVolumes(context.Background(), "ns", "db", "6Gi"); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{"db-1": "6Gi", "db-2": "9Gi", "other-1": "5Gi"} {
		claim, err := clientset.CoreV1().PersistentVolumeClaims("ns").Get(context.Background(), name, metav1.GetOptions{})
		if err != nil {
			t.Fatal(err)
		}
		got := claim.Spec.Resources.Requests[corev1.ResourceStorage]
		if got.String() != want {
			t.Errorf("%s: %s, want %s", name, got.String(), want)
		}
	}
	if err := client.GrowClusterVolumes(context.Background(), "ns", "absent", "6Gi"); err == nil {
		t.Error("a cluster with no volumes was reported grown")
	}
}

func TestClusterDiskFull(t *testing.T) {
	cluster := WithStorageSize(diskCluster(), "5Gi")
	if ClusterDiskFull(cluster) {
		t.Fatal("a cluster with no phase is not full")
	}
	cluster.Object["status"] = map[string]any{"phase": ClusterNotEnoughDisk}
	if !ClusterDiskFull(cluster) {
		t.Fatal("not seen")
	}
}

func diskCluster() *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]any{}}
}
