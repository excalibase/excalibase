package k8s

import (
	"context"
	"errors"
	"testing"

	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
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

// EXC-1191: the driver's report still showed the room of before a work disk, and a disk
// was grown into room that was gone. What claims hold on a server is never free, whatever the report says.
func TestNodeVolumeRoom_AVolumeTheReportDoesNotShowYetIsNotRoom(t *testing.T) {
	c, _, _ := lvmRoomClient(tenantLVMClass(),
		placedClaim("org-p1", "data", tenantClass, "node-a", "60Gi", "60Gi", nil),
		placedClaim("org-p2", "work-disk", tenantClass, "node-a", "40Gi", "40Gi", nil))
	seedLVMNodes(t, c, lvmNode("node-a", vgOf("150Gi", "80Gi")))
	if got := tenantRoom(t, c, "node-a"); got != 50*gib {
		t.Fatalf("room = %dGi, want 50Gi (150Gi less the 100Gi claimed)", got/gib)
	}
}

func TestNodeVolumeRoom_AGrowAskedForIsAlreadyTaken(t *testing.T) {
	c, _, _ := lvmRoomClient(tenantLVMClass(),
		placedClaim("org-p1", "data", tenantClass, "node-a", "50Gi", "5Gi", nil))
	seedLVMNodes(t, c, lvmNode("node-a", vgOf("100Gi", "95Gi")))
	if got := tenantRoom(t, c, "node-a"); got != 50*gib {
		t.Fatalf("room = %dGi, want 50Gi", got/gib)
	}
}

func TestNodeVolumeRoom_OnlyVolumesOfTheSameGroupCount(t *testing.T) {
	localPath := &storagev1.StorageClass{ObjectMeta: metav1.ObjectMeta{Name: "local"}, Provisioner: "rancher.io/local-path"}
	c, _, _ := lvmRoomClient(tenantLVMClass(), localPath,
		lvmClass("same-group", map[string]string{"volgroup": tenantGroup}),
		lvmClass("other-group", map[string]string{"volgroup": "elsewhere"}),
		placedClaim("org-p1", "a", "same-group", "node-a", "10Gi", "10Gi", nil),
		placedClaim("org-p1", "b", "other-group", "node-a", "20Gi", "20Gi", nil),
		placedClaim("org-p1", "c", "local", "node-a", "30Gi", "30Gi", nil),
		placedClaim("org-p1", "d", "gone-class", "node-a", "40Gi", "40Gi", nil),
		placedClaim("org-p1", "e", tenantClass, "node-b", "60Gi", "60Gi", nil))
	seedLVMNodes(t, c, lvmNode("node-a", vgOf("100Gi", "100Gi")))
	if got := tenantRoom(t, c, "node-a"); got != 90*gib {
		t.Fatalf("room = %dGi, want 90Gi (only the 10Gi of the same group on this server)", got/gib)
	}
}

// recorded gives the client a platform record holding disks.
func recorded(c *Client, disks ...AskedDisk) {
	c.SetAskedDisks(func(context.Context) ([]AskedDisk, error) { return disks, nil })
}

func askedDisk(namespace, cluster string, copies int, gibibytes int64) AskedDisk {
	return AskedDisk{Namespace: namespace, Cluster: cluster, Class: tenantClass, Bytes: gibibytes * gib, Copies: copies}
}

// The operator patches the claims a moment after the cluster is written: the recorded disk already counts.
func TestNodeVolumeRoom_ADiskTheRecordAsksForIsTakenBeforeItsClaimIs(t *testing.T) {
	c, _, _ := lvmRoomClient(tenantLVMClass(),
		placedClaim("org-p1", "pg-1", tenantClass, "node-a", "5Gi", "5Gi", map[string]string{cnpgClusterLabel: "pg"}),
		placedClaim("org-p1", "mysql-data-moco-my-0", tenantClass, "node-b", "5Gi", "5Gi",
			map[string]string{mocoInstanceLabel: "my", mocoCreatedByLabel: "moco"}))
	recorded(c, askedDisk("org-p1", AskedCluster("pg", "unused", false), 1, 50), askedDisk("org-p1", AskedCluster("unused", "my", true), 1, 20))
	seedLVMNodes(t, c, lvmNode("node-a", vgOf("100Gi", "95Gi")), lvmNode("node-b", vgOf("100Gi", "95Gi")))
	room, err := c.NodeVolumeRoom(context.Background(), tenantClass)
	if err != nil {
		t.Fatal(err)
	}
	if room["node-a"] != 50*gib || room["node-b"] != 80*gib {
		t.Fatalf("room = %dGi, %dGi; want 50Gi and 80Gi", room["node-a"]/gib, room["node-b"]/gib)
	}
}

// A copy that was asked for but has no volume yet takes room on a server that holds none of that database.
func TestNodeVolumeRoom_ACopyWithNoVolumeYetIsTaken(t *testing.T) {
	c, _, _ := lvmRoomClient(tenantLVMClass(),
		placedClaim("org-p1", "pg-1", tenantClass, "node-a", "30Gi", "30Gi", map[string]string{cnpgClusterLabel: "pg"}))
	recorded(c, askedDisk("org-p1", "pg", 2, 30), askedDisk("org-p2", "new", 1, 10))
	seedLVMNodes(t, c, lvmNode("node-a", vgOf("100Gi", "100Gi")), lvmNode("node-b", vgOf("90Gi", "90Gi")), lvmNode("node-c", vgOf("100Gi", "100Gi")))
	servers(t, c, server("node-a", corev1.NodeSpec{}), server("node-b", corev1.NodeSpec{}), server("node-c", corev1.NodeSpec{}))
	room, err := c.NodeVolumeRoom(context.Background(), tenantClass)
	if err != nil {
		t.Fatal(err)
	}
	// The second copy of pg goes to node-c (roomiest without one), then the new database to node-b.
	if room["node-a"] != 70*gib || room["node-b"] != 80*gib || room["node-c"] != 70*gib {
		t.Fatalf("room = %d, %d, %d GiB", room["node-a"]/gib, room["node-b"]/gib, room["node-c"]/gib)
	}
}

// However many projects there are, one read of the record and one list of claims: nothing per project.
func TestNodeVolumeRoom_ReadsNothingPerProject(t *testing.T) {
	c, clientset, dyn := lvmRoomClient(tenantLVMClass(), projectNamespace("org-p1"), projectNamespace("org-p2"))
	recorded(c, askedDisk("org-p1", "a", 1, 1), askedDisk("org-p2", "b", 1, 1))
	seedLVMNodes(t, c, lvmNode("node-a", vgOf("100Gi", "95Gi")))
	clientset.ClearActions()
	dyn.ClearActions()
	tenantRoom(t, c, "node-a")
	for _, action := range append(clientset.Actions(), dyn.Actions()...) {
		if action.GetResource().Resource == "namespaces" || action.GetNamespace() == "org-p1" || action.GetNamespace() == "org-p2" {
			t.Errorf("a room read asked %s %s in %q", action.GetVerb(), action.GetResource().Resource, action.GetNamespace())
		}
	}
}

// A thin pool is overprovisioned by design: what is claimed and recorded bounds nothing.
func TestNodeVolumeRoom_AThinClassIsNotBoundByWhatIsClaimed(t *testing.T) {
	c, _, _ := lvmRoomClient(lvmClass(tenantClass, map[string]string{"volgroup": tenantGroup, "thinProvision": "yes"}),
		placedClaim("org-p1", "data", tenantClass, "node-a", "90Gi", "90Gi", nil))
	seedLVMNodes(t, c, lvmNode("node-a", vgOf("100Gi", "95Gi")))
	if got := tenantRoom(t, c, "node-a"); got != 95*gib {
		t.Fatalf("room = %dGi, want the pool's 95Gi", got/gib)
	}
}

func TestNodeVolumeRoom_WhatCannotBeCountedIsUnknownNotRoom(t *testing.T) {
	for name, resourceName := range map[string]string{"claims": "persistentvolumeclaims"} {
		c, clientset, _ := lvmRoomClient(tenantLVMClass())
		clientset.PrependReactor("list", resourceName, func(k8stesting.Action) (bool, runtime.Object, error) {
			return true, nil, errors.New("api down")
		})
		seedLVMNodes(t, c, lvmNode("node-a", vgOf("100Gi", "95Gi")))
		if _, err := c.NodeVolumeRoom(context.Background(), tenantClass); !errors.Is(err, ErrStorageCapacityUnknown) {
			t.Errorf("%s unreadable: err = %v, want ErrStorageCapacityUnknown", name, err)
		}
	}
	c, _, _ := lvmRoomClient(tenantLVMClass())
	c.SetAskedDisks(func(context.Context) ([]AskedDisk, error) { return nil, errors.New("database down") })
	seedLVMNodes(t, c, lvmNode("node-a", vgOf("100Gi", "95Gi")))
	if _, err := c.NodeVolumeRoom(context.Background(), tenantClass); !errors.Is(err, ErrStorageCapacityUnknown) {
		t.Errorf("record unreadable: err = %v, want ErrStorageCapacityUnknown", err)
	}
}

// servers registers the cluster's nodes: a missing copy is only charged to one a database can be put on.
func servers(t *testing.T, c *Client, nodes ...*corev1.Node) {
	t.Helper()
	for _, node := range nodes {
		if _, err := c.clientset.CoreV1().Nodes().Create(context.Background(), node, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
}

func server(name string, spec corev1.NodeSpec) *corev1.Node {
	return &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: name}, Spec: spec}
}

// An empty drained or tainted server takes no database, so it must not take the charge either: the server
// that will get the copy would read as free.
func TestNodeVolumeRoom_AMissingCopyIsNotChargedToAServerThatTakesNoDatabase(t *testing.T) {
	c, _, _ := lvmRoomClient(tenantLVMClass())
	recorded(c, askedDisk("org-p1", "new", 1, 10))
	seedLVMNodes(t, c, lvmNode("node-a", vgOf("100Gi", "100Gi")), lvmNode("node-b", vgOf("100Gi", "100Gi")), lvmNode("node-c", vgOf("50Gi", "50Gi")))
	servers(t, c, server("node-a", corev1.NodeSpec{Unschedulable: true}),
		server("node-b", corev1.NodeSpec{Taints: []corev1.Taint{{Key: "k", Effect: corev1.TaintEffectNoSchedule}}}),
		server("node-c", corev1.NodeSpec{}))
	if got := tenantRoom(t, c, "node-c"); got != 40*gib {
		t.Fatalf("room = %dGi, want 40Gi", got/gib)
	}
}

// Where a database's volumes are is said by its claims. A row naming no class, or another one, must not make
// a volume that is already there count again.
func TestNodeVolumeRoom_APlacedVolumeIsNotChargedAgainForWhatTheRowSays(t *testing.T) {
	c, _, _ := lvmRoomClient(tenantLVMClass(), lvmClass("fast", map[string]string{"volgroup": "other"}),
		placedClaim("org-p1", "pg-1", "fast", "node-a", "30Gi", "30Gi", map[string]string{cnpgClusterLabel: "pg"}))
	recorded(c, askedDisk("org-p1", "pg", 2, 30))
	seedLVMNodes(t, c, lvmNode("node-a", vgOf("100Gi", "95Gi")), lvmNode("node-b", vgOf("100Gi", "95Gi")))
	servers(t, c, server("node-a", corev1.NodeSpec{}), server("node-b", corev1.NodeSpec{}))
	room, err := c.NodeVolumeRoom(context.Background(), tenantClass)
	if err != nil || room["node-a"] != 95*gib || room["node-b"] != 95*gib {
		t.Fatalf("room = %v, %v; want the report's 95Gi on both", room, err)
	}
}

func TestNodeVolumeRoom_ReadsEachStorageClassOnce(t *testing.T) {
	c, clientset, _ := lvmRoomClient(tenantLVMClass())
	recorded(c, askedDisk("org-p1", "a", 1, 1), askedDisk("org-p2", "b", 1, 1), askedDisk("org-p3", "c", 1, 1))
	seedLVMNodes(t, c, lvmNode("node-a", vgOf("100Gi", "95Gi")))
	servers(t, c, server("node-a", corev1.NodeSpec{}))
	clientset.ClearActions()
	tenantRoom(t, c, "node-a")
	reads := 0
	for _, action := range clientset.Actions() {
		if action.GetResource().Resource == "storageclasses" {
			reads++
		}
	}
	// One for the room asked about, one for the record.
	if reads > 2 {
		t.Errorf("%d reads of the class", reads)
	}
}

// A further copy is made as large as the database's volume is (room above the plan's disk included,
// EXC-1260); a database with no volume yet is charged what it will be made with.
func TestNodeVolumeRoom_MissingCopiesAreChargedTheVolumeTheyGet(t *testing.T) {
	c, _, _ := lvmRoomClient(tenantLVMClass(),
		placedClaim("org-p1", "pg-1", tenantClass, "node-a", "40Gi", "40Gi", map[string]string{cnpgClusterLabel: "pg"}))
	second, fresh := askedDisk("org-p1", "pg", 2, 30), askedDisk("org-p2", "new", 1, 10)
	second.NewBytes, fresh.NewBytes = 99*gib, 20*gib
	recorded(c, second, fresh)
	seedLVMNodes(t, c, lvmNode("node-a", vgOf("100Gi", "100Gi")), lvmNode("node-b", vgOf("90Gi", "90Gi")), lvmNode("node-c", vgOf("100Gi", "100Gi")))
	servers(t, c, server("node-a", corev1.NodeSpec{}), server("node-b", corev1.NodeSpec{}), server("node-c", corev1.NodeSpec{}))
	room, err := c.NodeVolumeRoom(context.Background(), tenantClass)
	if err != nil {
		t.Fatal(err)
	}
	// pg's second copy takes 40 GiB, as its first; the new database 20.
	if room["node-a"] != 60*gib || room["node-b"] != 70*gib || room["node-c"] != 60*gib {
		t.Fatalf("room = %d, %d, %d GiB", room["node-a"]/gib, room["node-b"]/gib, room["node-c"]/gib)
	}
}
