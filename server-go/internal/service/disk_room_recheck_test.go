package service

import (
	"context"
	"errors"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/storagebudget"
	"github.com/excalibase/provisioning-poc/internal/testutil/locktest"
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

// The second read is only worth anything while no other change can take the room: the storage budget is held.
func TestTheRoomIsReadAgainWhileTheStorageBudgetIsHeld(t *testing.T) {
	copiesChange := func(svc *ProvisioningService) error { return svc.SetCopies(context.Background(), testOpsDB, 2) }
	for name, change := range map[string]func(*ProvisioningService) error{
		"resize": func(svc *ProvisioningService) error { return svc.ResizeStorage(context.Background(), testOpsDB, "4Gi") },
		"tier": func(svc *ProvisioningService) error {
			return svc.ApplyOrgTier(context.Background(), testOpsDB, domain.Standard, AcceptRestart)
		},
		"copies": copiesChange,
	} {
		t.Run(name, func(t *testing.T) {
			svc, _, mock := setupCopiesTest(t)
			withVolumeRoom(svc, mock, map[string]int64{"node-0": 500 * gibibyte, "node-1": 500 * gibibyte, "node-2": 500 * gibibyte})
			held := heldDuringRoomReads(t, svc, mock)
			if err := change(svc); err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			if len(*held) < 2 || !(*held)[len(*held)-1] {
				t.Fatalf("budget held at each room read = %v; the last must be true", *held)
			}
		})
	}
}

func TestTheMySQLRoomIsReadAgainWhileTheStorageBudgetIsHeld(t *testing.T) {
	svc, store, mock := setupMySQLTest(t)
	withHA(svc)
	mock.Capacity = roomyNodes(3)
	inst := provisionMySQL(t, svc, store, "")
	setOrgTier(svc, "org1", domain.Standard)
	withMySQLRoom(svc, mock, inst.Namespace, 500*gibibyte)
	mock.VolumeRoom = map[string]int64{"node-0": 500 * gibibyte, "node": 500 * gibibyte}
	held := heldDuringRoomReads(t, svc, mock)
	if err := svc.ApplyOrgTier(context.Background(), inst.ProjectID, domain.Standard, AcceptRestart); err != nil {
		t.Fatal(err)
	}
	if len(*held) < 2 || !(*held)[len(*held)-1] {
		t.Fatalf("budget held at each room read = %v; the last must be true", *held)
	}
}

// heldDuringRoomReads records, at every read of the servers' room, whether the storage budget is held.
func heldDuringRoomReads(t *testing.T, svc *ProvisioningService, mock *k8s.MockClient) *[]bool {
	t.Helper()
	locks := locktest.NewSource()
	var key int64
	budget := budgetOf(mock, 10000*gib, 80)
	budget.ShareLock(func(k int64) storage.LeaderLock { key = k; return locks.Lock(k) })
	svc.SetStorageBudget(budget)
	held := &[]bool{}
	mock.OnVolumeRoom = func() {
		if key == 0 {
			*held = append(*held, false)
			return
		}
		lease, free, err := locks.Lock(key).Acquire(context.Background())
		if err != nil {
			t.Error(err)
			return
		}
		if free {
			_ = lease.Release(context.Background())
		}
		*held = append(*held, !free)
	}
	return held
}

// A sleeping database has no pod; its volumes still sit on a server and must grow there (EXC-1191).
func TestADiskWithNoRunningPodIsStillCheckedOnItsServer(t *testing.T) {
	for name, change := range map[string]func(*ProvisioningService) error{
		"resize": func(svc *ProvisioningService) error { return svc.ResizeStorage(context.Background(), testOpsDB, "4Gi") },
		"tier": func(svc *ProvisioningService) error {
			return svc.ApplyOrgTier(context.Background(), testOpsDB, domain.Standard, AcceptRestart)
		},
	} {
		t.Run(name, func(t *testing.T) {
			svc, _, mock := setupCopiesTest(t)
			withVolumeRoom(svc, mock, map[string]int64{"node-0": gibibyte, "node-1": 500 * gibibyte, "node-2": 500 * gibibyte})
			delete(mock.Pods, testOpsDBNS)
			mock.ClaimHosts = map[string][]string{testOpsDBNS + "/" + testOpsDBPostgres: {"node-0"}}
			before := opsCluster(t, mock)
			if err := change(svc); !errors.Is(err, ErrDiskRoomShort) {
				t.Fatalf("err = %v, want ErrDiskRoomShort", err)
			}
			if !equalUnstructured(before.Object, opsCluster(t, mock).Object) {
				t.Error("the cluster changed")
			}
		})
	}
}

// Copies take disk too: they are held to the platform's storage budget and to the servers' room, read again while held.
func TestSetCopies_RefusesWhenTheRoomWentOrTheBudgetIsFull(t *testing.T) {
	t.Run("room", func(t *testing.T) {
		svc, _, mock := setupCopiesTest(t)
		withVolumeRoom(svc, mock, map[string]int64{"node-0": 500 * gibibyte, "node-1": 500 * gibibyte, "node-2": 500 * gibibyte})
		mock.VolumeRoomThen = map[string]int64{"node-0": 500 * gibibyte, "node-1": 0, "node-2": 0}
		mock.VolumeRoomAsked = nil
		if err := svc.SetCopies(context.Background(), testOpsDB, 3); !errors.Is(err, ErrPlanDoesNotFit) {
			t.Fatalf("err = %v, want ErrPlanDoesNotFit", err)
		}
		if opsInstances(t, mock) != 1 || recordedCopies(t, svc.store.(*storage.FileSystemStore)) != 1 {
			t.Error("the copies changed although the room was gone")
		}
	})
	t.Run("budget", func(t *testing.T) {
		svc, _, mock := setupCopiesTest(t)
		mock.Storage = k8s.StorageAllocation{TenantBytes: 7 * gib}
		svc.SetStorageBudget(budgetOf(mock, 10*gib, 80))
		if err := svc.SetCopies(context.Background(), testOpsDB, 2); !errors.Is(err, storagebudget.ErrExceeded) {
			t.Fatalf("err = %v, want storagebudget.ErrExceeded", err)
		}
		if opsInstances(t, mock) != 1 {
			t.Error("the copies changed although the budget was full")
		}
	})
}

// A sleeping MySQL database has volumes and no pod: the server holding one needs no room for a new volume.
func TestMySQLCopies_AServerHoldingAVolumeNeedsNoRoomWithNoPod(t *testing.T) {
	svc, _, mock, inst := setupMySQLCopiesTest(t)
	svc.SetStorageClassPolicy(config.StorageClassPolicy{Default: "tenant"})
	mock.VolumeRoom = map[string]int64{"node-0": 0, "node-1": 500 * gibibyte, "node-2": 500 * gibibyte}
	delete(mock.Pods, inst.Namespace)
	mock.ClaimHosts = map[string][]string{inst.Namespace + "/" + k8s.MySQLClusterName(inst.Infra): {"node-0"}}
	if err := svc.SetCopies(context.Background(), inst.ProjectID, 3, AcceptWritePause); err != nil {
		t.Fatal(err)
	}
}

// MySQL copies are read again while the budget is held, and a room that went refuses them.
func TestMySQLCopies_TheRoomIsReadAgainWhileTheBudgetIsHeld(t *testing.T) {
	roomy := map[string]int64{"node-0": 500 * gibibyte, "node-1": 500 * gibibyte, "node-2": 500 * gibibyte}
	svc, _, mock, inst := setupMySQLCopiesTest(t)
	svc.SetStorageClassPolicy(config.StorageClassPolicy{Default: "tenant"})
	mock.VolumeRoom = roomy
	mock.VolumeRoomThen = map[string]int64{"node-0": 500 * gibibyte, "node-1": 0, "node-2": 0}
	mock.VolumeRoomAsked = nil
	held := heldDuringRoomReads(t, svc, mock)
	err := svc.SetCopies(context.Background(), inst.ProjectID, 3, AcceptWritePause)
	if !errors.Is(err, ErrPlanDoesNotFit) || runningMySQLCopies(t, mock, inst) != 1 {
		t.Fatalf("err = %v, copies %d; want a refusal and 1", err, runningMySQLCopies(t, mock, inst))
	}
	if len(*held) < 2 || !(*held)[len(*held)-1] {
		t.Fatalf("budget held at each room read = %v; the last must be true", *held)
	}
}

// A database being restored asks for its volumes too; a restore that stopped must not hold room for ever.
func TestAskedDisksCountARestoreThatIsRunning(t *testing.T) {
	svc, store, _ := setupCopiesTest(t)
	inst, _ := store.FindByProjectID(testOpsDB)
	for step, copies := range map[string]int{"": 1, domain.RestoreStepRestoreStopped: 0} {
		inst.Status, inst.CurrentStep = string(domain.StatusRestoring), step
		if got := askedDisksOf(svc, []*domain.DatabaseInstance{inst}); len(got) != 1 || got[0].Copies != copies {
			t.Errorf("step %q: %+v, want %d copies allowed for", step, got, copies)
		}
	}
}

// The platform's record of its databases is what counts before a claim is made or patched.
func TestAskedDisksAreTheRecordOfEveryDatabaseThatHoldsVolumes(t *testing.T) {
	svc, store, _ := setupCopiesTest(t)
	want := k8s.AskedDisk{Namespace: testOpsDBNS, Cluster: testOpsDBPostgres, Class: svc.storageClasses.Default, Bytes: 2 * gibibyte, Copies: 1, NewBytes: 5 * gibibyte}
	disks, err := svc.AskedDisks(context.Background())
	if err != nil || len(disks) != 1 || disks[0] != want {
		t.Fatalf("disks = %+v, %v; want %+v", disks, err, want)
	}
	inst, _ := store.FindByProjectID(testOpsDB)
	for status, copies := range map[string]int{string(domain.StageFailed): -1, string(domain.StatusDeleting): -1, "PAUSED": 0, string(domain.StatusProvisioning): 1} {
		inst.Status = status
		got := askedDisksOf(svc, []*domain.DatabaseInstance{inst})
		if copies < 0 && len(got) != 0 {
			t.Errorf("%s: %+v, want nothing", status, got)
		}
		if copies >= 0 && (len(got) != 1 || got[0].Copies != copies) {
			t.Errorf("%s: %+v, want %d missing copies allowed for", status, got, copies)
		}
	}
}

// A database with no volume yet is asked for with its room; no cluster is read for any of them.
func TestAskedDisksCarryTheNewVolumeAndReadNoCluster(t *testing.T) {
	svc, store, mock := setupCopiesTest(t)
	inst, _ := store.FindByProjectID(testOpsDB)
	inst.Status = string(domain.StatusProvisioning)
	before := len(mock.Calls)
	got := askedDisksOf(svc, []*domain.DatabaseInstance{inst})
	if len(got) != 1 || got[0].Bytes != 2*gibibyte || got[0].NewBytes != 5*gibibyte {
		t.Fatalf("asked = %+v, want the 2 GiB disk and a new volume of 5 GiB", got)
	}
	if len(mock.Calls) != before {
		t.Errorf("read the cluster: %v", mock.Calls[before:])
	}
}
