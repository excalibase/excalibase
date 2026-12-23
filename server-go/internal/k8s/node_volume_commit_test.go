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
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	k8stesting "k8s.io/client-go/testing"
)

const (
	tenantClass = "tenant"
	tenantGroup = "vg"
)

func vgOf(size, free string) map[string]interface{} {
	return map[string]interface{}{"name": tenantGroup, "size": size, "free": free}
}

// placedClaim is a claim whose volume lives on node, bound at capacity ("" while it is being made).
func placedClaim(namespace, name, class, node, request, capacity string, labels map[string]string) *corev1.PersistentVolumeClaim {
	pvc := budgetClaim(namespace, name, request, capacity, labels)
	pvc.Spec.StorageClassName = &class
	pvc.Annotations = map[string]string{selectedNodeAnnotation: node}
	return pvc
}

func tenantRoom(t *testing.T, c *Client, node string) int64 {
	t.Helper()
	room, err := c.NodeVolumeRoom(context.Background(), tenantClass)
	if err != nil {
		t.Fatal(err)
	}
	return room[node]
}

func tenantLVMClass() *storagev1.StorageClass {
	return lvmClass(tenantClass, map[string]string{"volgroup": tenantGroup})
}

// EXC-1191: the driver's report still showed the room of before a 50Gi work disk, and a disk
// was grown into room that was gone. What claims hold on a server is never free, whatever the report says.
func TestNodeVolumeRoom_AVolumeTheReportDoesNotShowYetIsNotRoom(t *testing.T) {
	c, _, _ := lvmRoomClient(tenantLVMClass(),
		placedClaim("org-p1", "data", tenantClass, "stg1", "83Gi", "83Gi", nil),
		placedClaim("org-p2", "work-disk", tenantClass, "stg1", "50Gi", "50Gi", nil))
	seedLVMNodes(t, c, lvmNode("stg1", vgOf("170Gi", "87Gi")))
	if got := tenantRoom(t, c, "stg1"); got != 37*gib {
		t.Fatalf("room = %dGi, want 37Gi (170Gi less the 133Gi claimed)", got/gib)
	}
}

func TestNodeVolumeRoom_AGrowAskedForIsAlreadyTaken(t *testing.T) {
	c, _, _ := lvmRoomClient(tenantLVMClass(),
		placedClaim("org-p1", "data", tenantClass, "stg1", "50Gi", "5Gi", nil))
	seedLVMNodes(t, c, lvmNode("stg1", vgOf("100Gi", "95Gi")))
	if got := tenantRoom(t, c, "stg1"); got != 50*gib {
		t.Fatalf("room = %dGi, want 50Gi", got/gib)
	}
}

func TestNodeVolumeRoom_OnlyVolumesOfTheSameGroupCount(t *testing.T) {
	localPath := &storagev1.StorageClass{ObjectMeta: metav1.ObjectMeta{Name: "local"}, Provisioner: "rancher.io/local-path"}
	c, _, _ := lvmRoomClient(tenantLVMClass(), localPath,
		lvmClass("same-group", map[string]string{"volgroup": tenantGroup}),
		lvmClass("other-group", map[string]string{"volgroup": "elsewhere"}),
		placedClaim("org-p1", "a", "same-group", "stg1", "10Gi", "10Gi", nil),
		placedClaim("org-p1", "b", "other-group", "stg1", "20Gi", "20Gi", nil),
		placedClaim("org-p1", "c", "local", "stg1", "30Gi", "30Gi", nil),
		placedClaim("org-p1", "d", "gone-class", "stg1", "40Gi", "40Gi", nil),
		placedClaim("org-p1", "e", tenantClass, "stg2", "60Gi", "60Gi", nil))
	seedLVMNodes(t, c, lvmNode("stg1", vgOf("100Gi", "100Gi")))
	if got := tenantRoom(t, c, "stg1"); got != 90*gib {
		t.Fatalf("room = %dGi, want 90Gi (only the 10Gi of the same group on this server)", got/gib)
	}
}

// The operator patches the claims a moment after the cluster is written: the cluster's disk already counts.
func TestNodeVolumeRoom_ADiskTheClusterAsksForIsTakenBeforeItsClaimIs(t *testing.T) {
	c, _, dyn := lvmRoomClient(tenantLVMClass(), projectNamespace("org-p1"),
		placedClaim("org-p1", "pg-1", tenantClass, "stg1", "5Gi", "5Gi", map[string]string{cnpgClusterLabel: "pg"}),
		placedClaim("org-p1", "mysql-data-moco-my-0", tenantClass, "stg2", "5Gi", "5Gi",
			map[string]string{mocoInstanceLabel: "my", mocoCreatedByLabel: "moco"}))
	c = c.WithMySQL(true).WithNodeVolumeRoom("openebs")
	ctx := context.Background()
	mustCreate(t, dyn, CNPGClusterGVR, "org-p1", cnpgCluster("org-p1", "pg", 1, "50Gi"))
	mustCreate(t, dyn, MOCOClusterGVR, "org-p1", mysqlClusterWithDisk("org-p1", "my", "20Gi"))
	seedLVMNodes(t, c, lvmNode("stg1", vgOf("100Gi", "95Gi")), lvmNode("stg2", vgOf("100Gi", "95Gi")))
	room, err := c.NodeVolumeRoom(ctx, tenantClass)
	if err != nil {
		t.Fatal(err)
	}
	if room["stg1"] != 50*gib || room["stg2"] != 80*gib {
		t.Fatalf("room = %dGi, %dGi; want 50Gi and 80Gi", room["stg1"]/gib, room["stg2"]/gib)
	}
}

func TestNodeVolumeRoom_WhatCannotBeCountedIsUnknownNotRoom(t *testing.T) {
	for name, resourceName := range map[string]string{"claims": "persistentvolumeclaims", "namespaces": "namespaces"} {
		c, clientset, _ := lvmRoomClient(tenantLVMClass())
		clientset.PrependReactor("list", resourceName, func(k8stesting.Action) (bool, runtime.Object, error) {
			return true, nil, errors.New("api down")
		})
		seedLVMNodes(t, c, lvmNode("stg1", vgOf("100Gi", "95Gi")))
		if _, err := c.NodeVolumeRoom(context.Background(), tenantClass); !errors.Is(err, ErrStorageCapacityUnknown) {
			t.Errorf("%s unreadable: err = %v, want ErrStorageCapacityUnknown", name, err)
		}
	}
}

func mustCreate(t *testing.T, dyn *dynamicfake.FakeDynamicClient, gvr schema.GroupVersionResource, namespace string, obj *unstructured.Unstructured) {
	t.Helper()
	if _, err := dyn.Resource(gvr).Namespace(namespace).Create(context.Background(), obj, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
}

func mysqlClusterWithDisk(namespace, name, size string) *unstructured.Unstructured {
	claim := map[string]interface{}{
		"metadata": map[string]interface{}{"name": mysqlDataClaim},
		"spec":     map[string]interface{}{"resources": map[string]interface{}{"requests": map[string]interface{}{"storage": size}}},
	}
	return &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "moco.cybozu.com/v1beta2", "kind": "MySQLCluster",
		"metadata": map[string]interface{}{"name": name, "namespace": namespace},
		"spec":     map[string]interface{}{"replicas": int64(1), "volumeClaimTemplates": []interface{}{claim}},
	}}
}
