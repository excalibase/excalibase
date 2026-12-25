package service

import (
	"context"
	"errors"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// giveRoom turns the test database into one made with room: a 2Gi plan disk on a 5Gi volume.
func giveRoom(t *testing.T, mock *k8s.MockClient) {
	t.Helper()
	cluster := opsCluster(t, mock)
	cluster.SetAnnotations(map[string]string{k8s.DiskRoomAnnotation: "3Gi"})
	if err := unstructured.SetNestedField(cluster.Object, "5Gi", "spec", "storage", "size"); err != nil {
		t.Fatal(err)
	}
	if err := mock.UpdateCRD(context.Background(), k8s.CNPGClusterGVR, cluster.GetNamespace(), cluster); err != nil {
		t.Fatal(err)
	}
}

func TestADatabaseWithRoomShowsAndGrowsItsPlanDisk(t *testing.T) {
	svc, store, mock := setupClusterChangeTest(t)
	giveRoom(t, mock)

	settings, err := svc.ClusterSettings(context.Background(), testOpsDB)
	if err != nil {
		t.Fatal(err)
	}
	if settings.StorageSize != "2Gi" {
		t.Errorf("settings show a %s disk, want the plan disk 2Gi", settings.StorageSize)
	}
	if err := svc.ResizeStorage(context.Background(), testOpsDB, "2Gi"); !errors.Is(err, ErrStorageShrink) {
		t.Errorf("the same plan disk again: %v, want ErrStorageShrink", err)
	}
	if err := svc.ResizeStorage(context.Background(), testOpsDB, "5Gi"); err != nil {
		t.Fatalf("grow to the plan's maximum: %v", err)
	}
	if got := clusterField(t, opsCluster(t, mock), "storage", "size"); got != "8Gi" {
		t.Errorf("volume = %q, want 8Gi: the plan disk and its room", got)
	}
	if inst, _ := store.FindByProjectID(testOpsDB); inst.StorageSize != "5Gi" {
		t.Errorf("recorded disk = %q, want the plan disk 5Gi", inst.StorageSize)
	}
}

func TestAPlanChangeAndMoreCopiesRecordThePlanDisk(t *testing.T) {
	svc, store, mock := setupClusterChangeTest(t)
	giveRoom(t, mock)
	setOrgTier(svc, "org1", domain.Standard)

	if err := svc.ApplyOrgTier(context.Background(), testOpsDB, domain.Standard, AcceptRestart); err != nil {
		t.Fatalf("move to the paid plan: %v", err)
	}
	if got := clusterField(t, opsCluster(t, mock), "storage", "size"); got != "60Gi" {
		t.Errorf("volume = %q, want the paid plan's 50Gi and its 10Gi of room", got)
	}
	if inst, _ := store.FindByProjectID(testOpsDB); inst.StorageSize != "50Gi" {
		t.Errorf("recorded disk = %q, want the plan disk 50Gi", inst.StorageSize)
	}
}
