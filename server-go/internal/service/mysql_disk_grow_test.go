package service

import (
	"context"
	"errors"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/api/resource"

	"github.com/excalibase/provisioning-poc/internal/config"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// EXC-1244: a MySQL disk grows the way a Postgres one does.
func setupMySQLGrowTest(t *testing.T) (*ProvisioningService, *storage.FileSystemStore, *k8s.MockClient, *domain.DatabaseInstance) {
	t.Helper()
	svc, store, mock := setupMySQLTest(t)
	withHA(svc)
	setOrgTier(svc, "org1", domain.Standard)
	mock.Capacity = roomyNodes(3)
	inst := provisionMySQL(t, svc, store, "")
	withMySQLRoom(svc, mock, inst.Namespace, 500*gibibyte)
	return svc, store, mock, inst
}

func mysqlDiskOf(t *testing.T, mock *k8s.MockClient, inst *domain.DatabaseInstance) string {
	t.Helper()
	disk, err := k8s.MySQLPlanDisk(mock.CRDs[inst.Namespace+"/"+k8s.MySQLClusterName(inst.Infra)])
	if err != nil {
		t.Fatal(err)
	}
	return disk.String()
}

func TestResizeStorageGrowsAMySQLDisk(t *testing.T) {
	svc, store, mock, inst := setupMySQLGrowTest(t)
	mock.Calls = nil
	if err := svc.ResizeStorage(context.Background(), inst.ProjectID, "60Gi"); err != nil {
		t.Fatalf("ResizeStorage: %v", err)
	}
	again, _ := store.FindByProjectID(inst.ProjectID)
	if got := mysqlDiskOf(t, mock, inst); got != "60Gi" || again.StorageSize != "60Gi" {
		t.Fatalf("cluster %s, record %s, want 60Gi", got, again.StorageSize)
	}
	want := "ClusterVolumesExpandable:" + inst.Namespace + "/" + k8s.MySQLClusterName(inst.Infra)
	if !strings.Contains(strings.Join(mock.Calls, " "), want) {
		t.Errorf("the volumes were not checked: %v", mock.Calls)
	}
}

func TestResizeStorageRefusesAMySQLDisk(t *testing.T) {
	cases := []struct {
		name, size string
		arrange    func(*k8s.MockClient)
		want       error
	}{
		{"smaller", "10Gi", nil, ErrStorageShrink},
		{"same", "50Gi", nil, ErrStorageShrink},
		{"above the plan", "100000Gi", nil, ErrStorageAbovePlan},
		{"volumes that cannot grow", "60Gi", func(m *k8s.MockClient) { m.VolumeExpansionError = k8s.ErrVolumeExpansionUnsupported }, k8s.ErrVolumeExpansionUnsupported},
		{"no room on the copy's server", "60Gi", func(m *k8s.MockClient) { m.VolumeRoom = map[string]int64{"node-0": gibibyte} }, ErrDiskRoomShort},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc, store, mock, inst := setupMySQLGrowTest(t)
			if tc.arrange != nil {
				tc.arrange(mock)
			}
			if err := svc.ResizeStorage(context.Background(), inst.ProjectID, tc.size); !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
			again, _ := store.FindByProjectID(inst.ProjectID)
			if got := mysqlDiskOf(t, mock, inst); got != "50Gi" || again.StorageSize != inst.StorageSize {
				t.Errorf("a refused grow left cluster %s record %s", got, again.StorageSize)
			}
		})
	}
}

// A second click while the first runs is refused by the project's lease.
func TestResizeStorageRefusesAMySQLDiskWhileAnotherChangeHoldsTheProject(t *testing.T) {
	svc, _, mock, inst := setupMySQLGrowTest(t)
	_, release, err := svc.holdProject(context.Background(), inst.ProjectID, OperationResize, requireActive)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	if err := svc.ResizeStorage(context.Background(), inst.ProjectID, "60Gi"); err == nil {
		t.Fatal("a second grow ran beside the first")
	}
	if got := mysqlDiskOf(t, mock, inst); got != "50Gi" {
		t.Errorf("disk %s", got)
	}
}

func volumeOf(t *testing.T, mock *k8s.MockClient, inst *domain.DatabaseInstance) resource.Quantity {
	t.Helper()
	volume, err := k8s.MySQLClusterDisk(mock.CRDs[inst.Namespace+"/"+k8s.MySQLClusterName(inst.Infra)])
	if err != nil {
		t.Fatal(err)
	}
	return volume
}

// EXC-1260: a database made with room grows its volume to the new plan disk plus that disk's room,
// and the servers are asked for what the volume really gains.
func TestResizeStorageGrowsAMySQLVolumeWithItsRoom(t *testing.T) {
	svc, _, mock, inst := setupMySQLGrowTest(t)
	before := volumeOf(t, mock, inst)
	room, err := config.DiskRoom("60Gi")
	if err != nil {
		t.Fatal(err)
	}
	want := resource.MustParse("60Gi")
	want.Add(room)
	gain := want.Value() - before.Value()
	mock.VolumeRoom = map[string]int64{"node-0": gain - 1}
	if err := svc.ResizeStorage(context.Background(), inst.ProjectID, "60Gi"); !errors.Is(err, ErrDiskRoomShort) {
		t.Fatalf("one byte less room than the volume gains: %v", err)
	}
	mock.VolumeRoom = map[string]int64{"node-0": gain}
	if err := svc.ResizeStorage(context.Background(), inst.ProjectID, "60Gi"); err != nil {
		t.Fatalf("ResizeStorage: %v", err)
	}
	if got := volumeOf(t, mock, inst); got.Cmp(want) != 0 {
		t.Fatalf("volume %s, want %s", got.String(), want.String())
	}
}
