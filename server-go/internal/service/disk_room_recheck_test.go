package service

import (
	"context"
	"errors"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	corev1 "k8s.io/api/core/v1"
)

// EXC-1191: the room is read again while the storage budget is held, right before the cluster is
// written. A disk another change took since the first check refuses this one, and nothing changes.
func TestResizeStorage_RefusesWhenTheRoomWentBeforeTheChange(t *testing.T) {
	svc, store, mock := setupCopiesTest(t)
	withVolumeRoom(svc, mock, map[string]int64{"node-0": 50 * gibibyte})
	mock.VolumeRoomThen = map[string]int64{"node-0": gibibyte}
	mock.VolumeRoomAsked = nil
	before := opsCluster(t, mock)

	err := svc.ResizeStorage(context.Background(), testOpsDB, "4Gi")
	if !errors.Is(err, ErrDiskRoomShort) {
		t.Fatalf("err = %v, want ErrDiskRoomShort", err)
	}
	if !equalUnstructured(before.Object, opsCluster(t, mock).Object) {
		t.Error("the cluster changed although the room was gone")
	}
	if inst, _ := store.FindByProjectID(testOpsDB); inst.StorageSize != "2Gi" {
		t.Errorf("a refused growth recorded %s", inst.StorageSize)
	}
}

func TestApplyOrgTier_RefusesWhenTheRoomWentBeforeTheChange(t *testing.T) {
	svc, store, mock := setupCopiesTest(t)
	withVolumeRoom(svc, mock, map[string]int64{"node-0": 500 * gibibyte, "node-1": 500 * gibibyte, "node-2": 500 * gibibyte})
	mock.VolumeRoomThen = map[string]int64{"node-0": gibibyte, "node-1": 500 * gibibyte, "node-2": 500 * gibibyte}
	mock.VolumeRoomAsked = nil
	before := opsCluster(t, mock)

	err := svc.ApplyOrgTier(context.Background(), testOpsDB, domain.Standard, AcceptRestart)
	if !errors.Is(err, ErrDiskRoomShort) {
		t.Fatalf("err = %v, want ErrDiskRoomShort", err)
	}
	if !equalUnstructured(before.Object, opsCluster(t, mock).Object) {
		t.Error("the cluster changed although a copy cannot grow")
	}
	if inst, _ := store.FindByProjectID(testOpsDB); inst.Tier != domain.Free || inst.StorageSize != "2Gi" {
		t.Errorf("a refused plan change recorded tier %s disk %s", inst.Tier, inst.StorageSize)
	}
}

func TestApplyOrgTier_MySQLRefusesWhenTheRoomWentBeforeTheChange(t *testing.T) {
	svc, store, mock := setupMySQLTest(t)
	withHA(svc)
	mock.Capacity = roomyNodes(3)
	inst := provisionMySQL(t, svc, store, "")
	setOrgTier(svc, "org1", domain.Standard)
	withMySQLRoom(svc, mock, inst.Namespace, 500*gibibyte)
	mock.VolumeRoomThen = map[string]int64{"node-0": gibibyte}
	mock.VolumeRoomAsked = nil

	err := svc.ApplyOrgTier(context.Background(), inst.ProjectID, domain.Standard, AcceptRestart)
	if !errors.Is(err, ErrDiskRoomShort) {
		t.Fatalf("err = %v, want ErrDiskRoomShort", err)
	}
	if again, _ := store.FindByProjectID(inst.ProjectID); again.Tier != domain.Free || again.StorageSize != inst.StorageSize {
		t.Errorf("a refused plan change recorded tier %s disk %s", again.Tier, again.StorageSize)
	}
}

func withMySQLRoom(svc *ProvisioningService, mock *k8s.MockClient, namespace string, room int64) {
	svc.SetStorageClassPolicy(config.StorageClassPolicy{Default: "tenant"})
	mock.Pods[namespace] = []corev1.Pod{{Spec: corev1.PodSpec{NodeName: "node-0"}}}
	mock.VolumeRoom = map[string]int64{"node-0": room}
}
