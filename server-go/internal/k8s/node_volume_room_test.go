package k8s

import (
	"context"
	"errors"
	"testing"

	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"
)

const gib = int64(1) << 30

func lvmRoomClient(objects ...runtime.Object) (*Client, *fake.Clientset, *dynamicfake.FakeDynamicClient) {
	c, clientset, dyn := budgetFakeClient(objects...)
	return c.WithNodeVolumeRoom("openebs"), clientset, dyn
}

func lvmClass(name string, params map[string]string) *storagev1.StorageClass {
	return &storagev1.StorageClass{ObjectMeta: metav1.ObjectMeta{Name: name}, Provisioner: lvmProvisioner, Parameters: params}
}

func vgWithFree(name, free string, pools ...map[string]interface{}) map[string]interface{} {
	group := map[string]interface{}{"name": name, "size": "500Gi", "free": free}
	if len(pools) > 0 {
		list := make([]interface{}, len(pools))
		for i, p := range pools {
			list[i] = p
		}
		group["thinPools"] = list
	}
	return group
}

func seedLVMNodes(t *testing.T, c *Client, nodes ...*unstructured.Unstructured) {
	t.Helper()
	for _, node := range nodes {
		if _, err := c.dynamicClient.Resource(LVMNodeGVR).Namespace("openebs").Create(context.Background(), node, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
}

func TestNodeVolumeRoom_IsTheLargestVolumeEachServerCanTake(t *testing.T) {
	c, _, _ := lvmRoomClient(lvmClass("tenant", map[string]string{"volgroup": "excalibase-tenants"}))
	seedLVMNodes(t, c,
		lvmNode("node-a", vgWithFree("excalibase-tenants", "32Gi"), vgWithFree("other", "400Gi")),
		lvmNode("node-b", vgWithFree("excalibase-tenants", "46Gi")),
		lvmNode("node-c", vgWithFree("excalibase-tenants", "41Gi")))
	room, err := c.NodeVolumeRoom(context.Background(), "tenant")
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]int64{"node-a": 32 * gib, "node-b": 46 * gib, "node-c": 41 * gib}
	for node, bytes := range want {
		if room[node] != bytes {
			t.Errorf("room[%s] = %d, want %d (only the class's volume group counts, the largest one)", node, room[node], bytes)
		}
	}
}

func TestNodeVolumeRoom_ThinClassAddsThePoolsFreeSpace(t *testing.T) {
	c, _, _ := lvmRoomClient(lvmClass("thin", map[string]string{"vgpattern": "^tenants.*", "thinProvision": "yes"}))
	seedLVMNodes(t, c, lvmNode("n1", vgWithFree("tenants-a", "10Gi",
		map[string]interface{}{"name": "tenants-a_thinpool", "free": "5Gi"},
		map[string]interface{}{"name": "unrelated", "free": "100Gi"})))
	room, err := c.NodeVolumeRoom(context.Background(), "thin")
	if err != nil || room["n1"] != 15*gib {
		t.Fatalf("room = %v, %v; want 15Gi (group free plus its own thin pool)", room, err)
	}
}

func pendingClaim(name, class, node, size string) *corev1.PersistentVolumeClaim {
	pvc := budgetClaim("p1", name, size, "", nil)
	pvc.Spec.StorageClassName = &class
	pvc.Status.Phase = corev1.ClaimPending
	if node != "" {
		pvc.Annotations = map[string]string{selectedNodeAnnotation: node}
	}
	return pvc
}

func TestNodeVolumeRoom_TakesOffClaimsAlreadyPlacedOnAServerButNotCreatedYet(t *testing.T) {
	c, _, _ := lvmRoomClient(lvmClass("tenant", map[string]string{"volgroup": "vg"}),
		pendingClaim("join", "tenant", "node-c", "30Gi"),
		pendingClaim("elsewhere", "other-class", "node-c", "5Gi"),
		pendingClaim("unplaced", "tenant", "", "5Gi"))
	seedLVMNodes(t, c, lvmNode("node-c", vgWithFree("vg", "40Gi")))
	room, err := c.NodeVolumeRoom(context.Background(), "tenant")
	if err != nil || room["node-c"] != 10*gib {
		t.Fatalf("room = %v, %v; want 10Gi (40Gi less the 30Gi claim waiting on node-c)", room, err)
	}
}

func TestNodeVolumeRoom_NotReportedIsNilNotZero(t *testing.T) {
	other := &storagev1.StorageClass{ObjectMeta: metav1.ObjectMeta{Name: "local-path"}, Provisioner: "rancher.io/local-path"}
	c, _, _ := lvmRoomClient(other)
	room, err := c.NodeVolumeRoom(context.Background(), "local-path")
	if err != nil || room != nil {
		t.Fatalf("a class the LVM driver does not serve: room = %v, err = %v; want nil, nil", room, err)
	}
	if room, err = c.WithNodeVolumeRoom("").NodeVolumeRoom(context.Background(), "local-path"); err != nil || room != nil {
		t.Fatalf("no LVM namespace configured: room = %v, err = %v; want nil, nil", room, err)
	}
}

func TestNodeVolumeRoom_UnreadableIsUnknownNotRoom(t *testing.T) {
	c, _, _ := lvmRoomClient()
	if _, err := c.NodeVolumeRoom(context.Background(), "missing"); !errors.Is(err, ErrStorageCapacityUnknown) {
		t.Fatalf("a class that cannot be read: err = %v, want ErrStorageCapacityUnknown", err)
	}
}
