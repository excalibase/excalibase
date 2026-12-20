//go:build integration

package k8s

import (
	"context"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/imagepull"
	"github.com/excalibase/provisioning-poc/internal/testutil/containerstart"
	"github.com/excalibase/provisioning-poc/internal/testutil/k3smirror"
	"github.com/excalibase/provisioning-poc/internal/testutil/testimages"
	"github.com/testcontainers/testcontainers-go/modules/k3s"
	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/clientcmd"
)

// GrowClusterVolumes against a real API server: the claims of one CNPG-labelled
// cluster are patched through the real admission chain and the label selector,
// another cluster's claim is not touched, and the whole of ClusterVolumesExpandable
// -> GrowClusterVolumes agrees with the API server's own resize rule (a class that
// does not allow expansion refuses the patch).
// Run with: go test ./internal/k8s/ -tags=integration -run TestK3sGrowClusterVolumes -v -timeout 5m
func TestK3sGrowClusterVolumes(t *testing.T) {
	ctx := context.Background()
	cs, client := startGrowTestCluster(ctx, t)
	const ns = "default"
	yes := true
	addExpansionClass(ctx, t, cs, "grows", &yes)
	addExpansionClass(ctx, t, cs, "fixed", nil)
	names := map[string]string{"a-postgres-1": "a-postgres", "a-postgres-2": "a-postgres", "b-postgres-1": "b-postgres", "c-postgres-1": "c-postgres"}
	for name, cluster := range names {
		class := "grows"
		if cluster == "c-postgres" {
			class = "fixed"
		}
		addBoundClaim(ctx, t, cs, ns, name, cluster, class)
	}
	if err := client.ClusterVolumesExpandable(ctx, ns, "a-postgres"); err != nil {
		t.Fatalf("expandable: %v", err)
	}
	if err := client.GrowClusterVolumes(ctx, ns, "a-postgres", "3Gi"); err != nil {
		t.Fatalf("GrowClusterVolumes: %v", err)
	}
	want := map[string]string{"a-postgres-1": "3Gi", "a-postgres-2": "3Gi", "b-postgres-1": "1Gi", "c-postgres-1": "1Gi"}
	for name, size := range want {
		if got := requestedSize(ctx, t, cs, ns, name); got != size {
			t.Errorf("%s asks for %s, want %s", name, got, size)
		}
	}
	// Control: the same call on a class that does not allow expansion is refused by the API server.
	if err := client.GrowClusterVolumes(ctx, ns, "c-postgres", "3Gi"); err == nil {
		t.Error("a class that does not allow expansion accepted the patch")
	}
}

func startGrowTestCluster(ctx context.Context, t *testing.T) (kubernetes.Interface, *Client) {
	t.Helper()
	if err := imagepull.EnsureLocal(ctx, testimages.K3S1316); err != nil {
		t.Fatal(err)
	}
	container, err := containerstart.Start(ctx, func() (*k3s.K3sContainer, error) {
		return k3s.Run(ctx, testimages.K3S1316, k3smirror.Option())
	}, containerstart.Terminate)
	if err != nil {
		t.Fatalf("k3s start: %v", err)
	}
	t.Cleanup(func() { _ = container.Terminate(ctx) })
	kubeconfig, err := container.GetKubeConfig(ctx)
	if err != nil {
		t.Fatalf("get kubeconfig: %v", err)
	}
	restCfg, err := clientcmd.RESTConfigFromKubeConfig(kubeconfig)
	if err != nil {
		t.Fatalf("parse kubeconfig: %v", err)
	}
	cs, _ := kubernetes.NewForConfig(restCfg)
	dyn, _ := dynamic.NewForConfig(restCfg)
	return cs, &Client{clientset: cs, dynamicClient: dyn, restConfig: restCfg, projectAccess: testAccess}
}

func addExpansionClass(ctx context.Context, t *testing.T, cs kubernetes.Interface, name string, expand *bool) {
	t.Helper()
	class := &storagev1.StorageClass{
		ObjectMeta: metav1.ObjectMeta{Name: name}, Provisioner: "rancher.io/local-path", AllowVolumeExpansion: expand,
	}
	if _, err := cs.StorageV1().StorageClasses().Create(ctx, class, metav1.CreateOptions{}); err != nil {
		t.Fatalf("create class %s: %v", name, err)
	}
}

// addBoundClaim makes a 1Gi claim bound to a static volume of its own: a claim
// that is not bound cannot change its size.
func addBoundClaim(ctx context.Context, t *testing.T, cs kubernetes.Interface, ns, name, cluster, class string) {
	t.Helper()
	pv := &corev1.PersistentVolume{
		ObjectMeta: metav1.ObjectMeta{Name: "pv-" + name},
		Spec: corev1.PersistentVolumeSpec{
			Capacity:         corev1.ResourceList{corev1.ResourceStorage: resource.MustParse("1Gi")},
			AccessModes:      []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce},
			StorageClassName: class,
			PersistentVolumeSource: corev1.PersistentVolumeSource{
				HostPath: &corev1.HostPathVolumeSource{Path: "/tmp/" + name},
			},
		},
	}
	if _, err := cs.CoreV1().PersistentVolumes().Create(ctx, pv, metav1.CreateOptions{}); err != nil {
		t.Fatalf("create volume %s: %v", name, err)
	}
	pvc := &corev1.PersistentVolumeClaim{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns, Labels: map[string]string{"cnpg.io/cluster": cluster}},
		Spec: corev1.PersistentVolumeClaimSpec{
			AccessModes:      []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce},
			StorageClassName: &class,
			VolumeName:       "pv-" + name,
			Resources: corev1.VolumeResourceRequirements{
				Requests: corev1.ResourceList{corev1.ResourceStorage: resource.MustParse("1Gi")},
			},
		},
	}
	if _, err := cs.CoreV1().PersistentVolumeClaims(ns).Create(ctx, pvc, metav1.CreateOptions{}); err != nil {
		t.Fatalf("create claim %s: %v", name, err)
	}
	waitClaimBound(ctx, t, cs, ns, name)
}

func requestedSize(ctx context.Context, t *testing.T, cs kubernetes.Interface, ns, name string) string {
	t.Helper()
	pvc, err := cs.CoreV1().PersistentVolumeClaims(ns).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		t.Fatalf("get %s: %v", name, err)
	}
	size := pvc.Spec.Resources.Requests[corev1.ResourceStorage]
	return size.String()
}

func waitClaimBound(ctx context.Context, t *testing.T, cs kubernetes.Interface, ns, name string) {
	t.Helper()
	deadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) {
		pvc, err := cs.CoreV1().PersistentVolumeClaims(ns).Get(ctx, name, metav1.GetOptions{})
		if err == nil && pvc.Status.Phase == corev1.ClaimBound {
			return
		}
		time.Sleep(time.Second)
	}
	t.Fatalf("claim %s never bound", name)
}
