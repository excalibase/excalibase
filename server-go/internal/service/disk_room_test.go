package service

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const gibibyte = int64(1) << 30

// The staging case (EXC-1056): 50 GiB copies, rooms 35.8, 49.0 and 40.0 GiB.
func TestNoDiskBecause_PerServerMath(t *testing.T) {
	staging := map[string]int64{"stg1": 358 * gibibyte / 10, "stg2": 49 * gibibyte, "stg3": 40 * gibibyte}
	ask := diskAsk{Want: 50 * gibibyte, Have: 50 * gibibyte}
	cases := map[string]struct {
		node     string
		host     bool
		headroom int
		refused  bool
	}{
		"a server that must take a copy and is short":          {"stg3", false, 0, true},
		"every server short, the one with most room too":       {"stg2", false, 0, true},
		"a server already holding a copy needs no new room":    {"stg1", true, 0, false},
		"a server with no report has no room":                  {"stg9", false, 0, true},
		"room exactly the disk fits with no headroom":          {"x", false, 0, false},
		"the same room is short once headroom is held back":    {"x", false, 15, true},
		"headroom above 100 is ignored like the CPU rule does": {"x", false, 150, false},
	}
	for name, c := range cases {
		room := staging
		if c.node == "x" {
			room = map[string]int64{"x": 50 * gibibyte}
		}
		got := noDiskBecause(room, c.node, c.host, ask, c.headroom)
		if (got != "") != c.refused {
			t.Errorf("%s: %q, refused=%v want %v", name, got, got != "", c.refused)
		}
	}
	if why := noDiskBecause(staging, "stg3", false, ask, 0); !strings.Contains(why, "50Gi") {
		t.Errorf("the reason %q does not say the disk a copy needs", why)
	}
}

func TestNoDiskBecause_AHostNeedsOnlyTheGrowth(t *testing.T) {
	room := map[string]int64{"a": 8 * gibibyte}
	grow := diskAsk{Want: 20 * gibibyte, Have: 10 * gibibyte}
	if why := noDiskBecause(room, "a", true, grow, 0); !strings.Contains(why, "needs 10Gi") {
		t.Errorf("growing 10Gi with 8Gi free: %q, want a refusal for the 10Gi of growth, not the 20Gi volume", why)
	}
	if why := noDiskBecause(room, "a", true, diskAsk{Want: 16 * gibibyte, Have: 10 * gibibyte}, 0); why != "" {
		t.Errorf("growing 6Gi with 8Gi free: %q, want none", why)
	}
}

func withVolumeRoom(svc *ProvisioningService, mock *k8s.MockClient, rooms map[string]int64) {
	svc.SetStorageClassPolicy(config.StorageClassPolicy{Default: "tenant"})
	mock.VolumeRoom = rooms
	nodes := make([]k8s.NodeCapacity, 0, len(rooms))
	for _, name := range []string{"node-0", "node-1", "node-2"} {
		nodes = append(nodes, k8s.NodeCapacity{Name: name, AllocatableCPUMilli: 32000, AllocatableMemBytes: 64 << 30})
	}
	mock.Capacity = k8s.ClusterCapacity{Nodes: nodes}
	// The only copy runs on node-0.
	mock.Pods[testOpsDBNS] = []corev1.Pod{{
		ObjectMeta: metav1.ObjectMeta{Name: "ops-db-postgres-1", Labels: map[string]string{"cnpg.io/cluster": testOpsDBPostgres, "cnpg.io/podRole": "instance"}},
		Spec:       corev1.PodSpec{NodeName: "node-0"},
	}}
}

// The cluster's disk is 2Gi: a server needs 2Gi for each new copy.
func TestSetCopies_RefusesWhenAServerThatMustTakeACopyLacksDiskRoom(t *testing.T) {
	svc, store, mock := setupCopiesTest(t)
	// Eleven GiB free in all, more than the 4 GiB two copies need, but node-2 has 1 GiB.
	withVolumeRoom(svc, mock, map[string]int64{"node-0": 0, "node-1": 10 * gibibyte, "node-2": gibibyte})
	err := svc.SetCopies(context.Background(), testOpsDB, 3)
	if !errors.Is(err, ErrPlanDoesNotFit) {
		t.Fatalf("err = %v, want ErrPlanDoesNotFit", err)
	}
	if !strings.Contains(err.Error(), "node-2: not enough disk room") {
		t.Errorf("the refusal %q does not name the server and the disk", err)
	}
	if got := opsInstances(t, mock); got != 1 {
		t.Errorf("a refusal changed the cluster to %d instances", got)
	}
	if got := recordedCopies(t, store); got != 1 {
		t.Errorf("a refusal changed the record to %d", got)
	}
	// Control: the same project asks for two copies, which node-1 can take.
	if err := svc.SetCopies(context.Background(), testOpsDB, 2); err != nil {
		t.Fatalf("two copies fit on node-1: %v", err)
	}
}

func TestSetCopies_AdmitsWhenEveryServerThatMustTakeACopyHasRoom(t *testing.T) {
	svc, _, mock := setupCopiesTest(t)
	withVolumeRoom(svc, mock, map[string]int64{"node-0": 0, "node-1": 10 * gibibyte, "node-2": 10 * gibibyte})
	if err := svc.SetCopies(context.Background(), testOpsDB, 3); err != nil {
		t.Fatalf("SetCopies: %v", err)
	}
	if got := opsInstances(t, mock); got != 3 {
		t.Errorf("instances = %d, want 3", got)
	}
	if len(mock.VolumeRoomAsked) == 0 || mock.VolumeRoomAsked[0] != "tenant" {
		t.Errorf("asked %v, want the tenant class", mock.VolumeRoomAsked)
	}
}

func TestSetCopies_NoPerServerReportIsNotACheck(t *testing.T) {
	svc, _, mock := setupCopiesTest(t)
	withVolumeRoom(svc, mock, nil)
	if err := svc.SetCopies(context.Background(), testOpsDB, 3); err != nil {
		t.Fatalf("an install with no per-server report must behave as before: %v", err)
	}
}

func TestSetCopies_AnUnreadableReportIsRefusedNotTakenAsRoom(t *testing.T) {
	svc, _, mock := setupCopiesTest(t)
	withVolumeRoom(svc, mock, map[string]int64{"node-1": 10 * gibibyte, "node-2": 10 * gibibyte})
	mock.VolumeRoomErr = k8s.ErrStorageCapacityUnknown
	err := svc.SetCopies(context.Background(), testOpsDB, 3)
	if !errors.Is(err, ErrNodePlacementUnknown) {
		t.Fatalf("err = %v, want ErrNodePlacementUnknown", err)
	}
	if got := opsInstances(t, mock); got != 1 {
		t.Errorf("instances = %d, want 1", got)
	}
}

func TestResizeStorage_RefusesWhenAServerHoldingACopyCannotGrowTheVolume(t *testing.T) {
	svc, store, mock := setupCopiesTest(t)
	withVolumeRoom(svc, mock, map[string]int64{"node-0": gibibyte, "node-1": 50 * gibibyte, "node-2": 50 * gibibyte})
	err := svc.ResizeStorage(context.Background(), testOpsDB, "4Gi") // +2Gi on node-0, which has 1Gi
	if !errors.Is(err, ErrDiskRoomShort) {
		t.Fatalf("err = %v, want ErrDiskRoomShort", err)
	}
	inst, _ := store.FindByProjectID(testOpsDB)
	if inst.StorageSize != "2Gi" {
		t.Errorf("a refused growth recorded %s", inst.StorageSize)
	}
	// Control: growth within the room of the server holding the copy.
	if err := svc.ResizeStorage(context.Background(), testOpsDB, "3Gi"); err != nil {
		t.Fatalf("+1Gi fits on node-0: %v", err)
	}
}

func TestRequireDiskSpread_NewDatabaseNeedsAServerWithRoomForEachCopy(t *testing.T) {
	svc, _, mock := setupCopiesTest(t)
	withVolumeRoom(svc, mock, map[string]int64{"node-0": 60 * gibibyte, "node-1": 60 * gibibyte, "node-2": 10 * gibibyte})
	three := config.TierConfig{Instances: 3, StorageSize: "50Gi"}
	if err := svc.RequireDiskSpread(context.Background(), "tenant", three); !errors.Is(err, ErrNotEnoughCapacity) {
		t.Errorf("three 50Gi copies with one short server: err = %v, want ErrNotEnoughCapacity", err)
	}
	two := config.TierConfig{Instances: 2, StorageSize: "50Gi"}
	if err := svc.RequireDiskSpread(context.Background(), "tenant", two); err != nil {
		t.Errorf("two copies fit on the two roomy servers: %v", err)
	}
	// A single copy has nothing to spread but still needs one server with room.
	mock.VolumeRoom = map[string]int64{"node-0": 10 * gibibyte, "node-1": 10 * gibibyte, "node-2": 10 * gibibyte}
	one := config.TierConfig{Instances: 1, StorageSize: "50Gi"}
	if err := svc.RequireDiskSpread(context.Background(), "tenant", one); !errors.Is(err, ErrNotEnoughCapacity) {
		t.Errorf("one 50Gi copy with no server that has 50Gi: err = %v", err)
	}
}

func TestClusterSettings_SaysHowManyCopiesWaitForRoom(t *testing.T) {
	svc, _, mock := setupCopiesTest(t)
	withVolumeRoom(svc, mock, map[string]int64{"node-0": 0})
	pending := corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "ops-db-postgres-3", Labels: map[string]string{"cnpg.io/cluster": testOpsDBPostgres, "cnpg.io/podRole": "instance"}},
		Status: corev1.PodStatus{Phase: corev1.PodPending, Conditions: []corev1.PodCondition{{
			Type: corev1.PodScheduled, Status: corev1.ConditionFalse, Reason: corev1.PodReasonUnschedulable,
			Message: "0/3 nodes are available: 3 node(s) did not have enough free storage.",
		}}},
	}
	other := pending
	other.Name = "ops-db-postgres-4"
	other.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodScheduled, Status: corev1.ConditionFalse,
		Reason: corev1.PodReasonUnschedulable, Message: "0/3 nodes are available: 3 Insufficient cpu."}}
	mock.Pods[testOpsDBNS] = append(mock.Pods[testOpsDBNS], pending, other)
	settings, err := svc.ClusterSettings(context.Background(), testOpsDB)
	if err != nil {
		t.Fatal(err)
	}
	if settings.CopiesWaitingForRoom != 1 {
		t.Errorf("CopiesWaitingForRoom = %d, want 1 (only the copy short of storage)", settings.CopiesWaitingForRoom)
	}
}

func TestApplyOrgTier_RefusesAPlanWhoseDiskAServerHoldingACopyCannotGrowTo(t *testing.T) {
	svc, _, mock := setupCopiesTest(t)
	withVolumeRoom(svc, mock, map[string]int64{"node-0": gibibyte, "node-1": 500 * gibibyte, "node-2": 500 * gibibyte})
	before := opsCluster(t, mock)
	err := svc.ApplyOrgTier(context.Background(), testOpsDB, domain.Standard)
	if !errors.Is(err, ErrDiskRoomShort) {
		t.Fatalf("err = %v, want ErrDiskRoomShort: the copy on node-0 cannot grow to the plan's disk", err)
	}
	if !equalUnstructured(before.Object, opsCluster(t, mock).Object) {
		t.Error("the cluster changed although a copy cannot grow")
	}
	// Control: the same change when node-0 has the room.
	mock.VolumeRoom["node-0"] = 500 * gibibyte
	if err := svc.ApplyOrgTier(context.Background(), testOpsDB, domain.Standard); err != nil {
		t.Fatalf("with room on every server the plan applies: %v", err)
	}
}

func TestMySQLCopies_RefusesWhenAServerThatMustTakeACopyLacksDiskRoom(t *testing.T) {
	svc, _, mock, inst := setupMySQLCopiesTest(t)
	svc.SetStorageClassPolicy(config.StorageClassPolicy{Default: "tenant"})
	nodes := []string{"node-0", "node-1", "node-2"}
	mock.VolumeRoom = map[string]int64{nodes[0]: 0, nodes[1]: 500 * gibibyte, nodes[2]: 0}
	mock.Pods[inst.Namespace] = []corev1.Pod{{Spec: corev1.PodSpec{NodeName: "node-0"}}}
	err := svc.SetCopies(context.Background(), inst.ProjectID, 3, AcceptWritePause)
	if !errors.Is(err, ErrPlanDoesNotFit) {
		t.Fatalf("err = %v, want ErrPlanDoesNotFit", err)
	}
	if got := runningMySQLCopies(t, mock, inst); got != 1 {
		t.Errorf("a refusal moved MySQL to %d replicas", got)
	}
	mock.VolumeRoom[nodes[2]] = 500 * gibibyte
	if err := svc.SetCopies(context.Background(), inst.ProjectID, 3, AcceptWritePause); err != nil {
		t.Fatalf("with room on both new servers: %v", err)
	}
}

func TestProvision_RefusesANewDatabaseWhenNoServerHasRoomForItsDisk(t *testing.T) {
	svc, _, mock := setupProvisioningTest(t)
	setOrgTier(svc, "org1", domain.Standard)
	withVolumeRoom(svc, mock, map[string]int64{"node-0": gibibyte, "node-1": gibibyte, "node-2": gibibyte})
	if _, err := provisionIn(svc, "org1"); !errors.Is(err, ErrNotEnoughCapacity) {
		t.Fatalf("err = %v, want ErrNotEnoughCapacity", err)
	}
	mock.VolumeRoom = map[string]int64{"node-0": 500 * gibibyte, "node-1": 500 * gibibyte, "node-2": 500 * gibibyte}
	if _, err := provisionIn(svc, "org1"); err != nil {
		t.Fatalf("with room on three servers: %v", err)
	}
}

// A MySQL plan change grows each copy's disk to the plan's start, on the server the copy runs on.
func TestApplyOrgTier_MySQLRefusesADiskAServerHoldingACopyCannotGrowTo(t *testing.T) {
	svc, store, mock := setupMySQLTest(t)
	withHA(svc)
	mock.Capacity = roomyNodes(3)
	inst := provisionMySQL(t, svc, store, "") // on the Free plan's disk
	setOrgTier(svc, "org1", domain.Standard)
	svc.SetStorageClassPolicy(config.StorageClassPolicy{Default: "tenant"})
	mock.Pods[inst.Namespace] = []corev1.Pod{{Spec: corev1.PodSpec{NodeName: "node-0"}}}
	mock.VolumeRoom = map[string]int64{"node-0": gibibyte}
	err := svc.ApplyOrgTier(context.Background(), inst.ProjectID, domain.Standard)
	if !errors.Is(err, ErrDiskRoomShort) {
		t.Fatalf("err = %v, want ErrDiskRoomShort", err)
	}
	if again, _ := store.FindByProjectID(inst.ProjectID); again.Tier != domain.Free || again.StorageSize != inst.StorageSize {
		t.Errorf("a refused plan change recorded tier %s disk %s", again.Tier, again.StorageSize)
	}
	mock.VolumeRoom["node-0"] = 500 * gibibyte
	if err := svc.ApplyOrgTier(context.Background(), inst.ProjectID, domain.Standard); err != nil {
		t.Fatalf("with room the plan applies: %v", err)
	}
}
