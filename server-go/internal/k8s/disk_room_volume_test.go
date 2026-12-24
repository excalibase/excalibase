package k8s

import (
	"testing"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
)

func volumeSizes(t *testing.T, cluster interface {
	GetAnnotations() map[string]string
}) string {
	t.Helper()
	return cluster.GetAnnotations()[DiskRoomAnnotation]
}

func freeClusterOpts(t *testing.T) PostgreSQLClusterOpts {
	t.Helper()
	tier, err := config.GetTierConfig(domain.Free)
	if err != nil {
		t.Fatal(err)
	}
	return PostgreSQLClusterOpts{ProjectID: "p", Infra: domain.NewInfraNames("p"), Namespace: "ns", Tier: tier}
}

func TestANewDatabaseGetsItsPlanDiskPlusRoom(t *testing.T) {
	cluster := BuildPostgreSQLCluster(freeClusterOpts(t))
	size, err := ClusterStorageSize(cluster)
	if err != nil || size.String() != "8Gi" {
		t.Fatalf("volume %s, %v; want 8Gi", size.String(), err)
	}
	plan, err := ClusterPlanDisk(cluster)
	if err != nil || plan.String() != "5Gi" {
		t.Fatalf("plan disk %s, %v; want 5Gi", plan.String(), err)
	}
	if got := volumeSizes(t, cluster); got != "3Gi" {
		t.Errorf("room annotation %q, want 3Gi", got)
	}
}

func TestADatabaseMadeBeforeKeepsItsDisk(t *testing.T) {
	old := BuildPostgreSQLCluster(freeClusterOpts(t))
	old.SetAnnotations(nil)
	old = WithStorageSize(old, "5Gi")

	grown := WithPlanDisk(old, "20Gi")
	if size, _ := ClusterStorageSize(grown); size.String() != "20Gi" {
		t.Errorf("volume %s, want 20Gi: an older database gets no room unasked", size.String())
	}
	tier, _ := config.GetTierConfig(domain.Standard)
	changed := WithTier(old, tier, "50Gi")
	if size, _ := ClusterStorageSize(changed); size.String() != "50Gi" {
		t.Errorf("after a plan change the volume is %s, want 50Gi", size.String())
	}
}

func TestGrowingAndPlanChangesKeepTheRoom(t *testing.T) {
	cluster := BuildPostgreSQLCluster(freeClusterOpts(t))

	tier, _ := config.GetTierConfig(domain.Standard)
	paid := WithTier(cluster, tier, "50Gi")
	if size, _ := ClusterStorageSize(paid); size.String() != "60Gi" {
		t.Errorf("paid volume %s, want 60Gi", size.String())
	}
	grown := WithPlanDisk(paid, "200Gi")
	if size, _ := ClusterStorageSize(grown); size.String() != "236Gi" {
		t.Errorf("grown volume %s, want 236Gi", size.String())
	}
	if plan, _ := ClusterPlanDisk(grown); plan.String() != "200Gi" {
		t.Errorf("grown plan disk %s, want 200Gi", plan.String())
	}
	if before, _ := ClusterStorageSize(cluster); before.String() != "8Gi" {
		t.Errorf("the cluster passed in was modified: %s", before.String())
	}
}

func TestARestoredDatabaseGetsTheRoomToo(t *testing.T) {
	cluster, err := BuildRestoreCluster(RestoreClusterOpts{Cluster: freeClusterOpts(t), SourceProjectID: "old",
		Store: ObjectStoreOpts{Bucket: "b", SecretName: "s"}})
	if err != nil {
		t.Fatal(err)
	}
	if size, _ := ClusterStorageSize(cluster); size.String() != "8Gi" {
		t.Errorf("restored volume %s, want 8Gi", size.String())
	}
}

// A new MySQL database gets no room until it has a guard of its own; one that carries the mark keeps it.
func TestAMySQLDatabaseKeepsItsRoomWhenItChanges(t *testing.T) {
	tier, err := config.GetTierConfig(domain.Free)
	if err != nil {
		t.Fatal(err)
	}
	cluster, err := BuildMySQLCluster(MySQLClusterOpts{ProjectID: "p", Namespace: "ns", Tier: tier, Image: "mysql:8.4.10"})
	if err != nil {
		t.Fatal(err)
	}
	if HasDiskRoom(cluster) {
		t.Fatal("a new MySQL database was given room with no guard to go with it")
	}
	volumeForPlanDisk(cluster, "5Gi")

	wantDisk := func(volume, plan string) {
		t.Helper()
		got, err := MySQLClusterDisk(cluster)
		if err != nil || got.String() != volume {
			t.Fatalf("volume %s, %v; want %s", got.String(), err, volume)
		}
		planned, err := MySQLPlanDisk(cluster)
		if err != nil || planned.String() != plan {
			t.Fatalf("plan disk %s, %v; want %s", planned.String(), err, plan)
		}
	}
	standard, _ := config.GetTierConfig(domain.Standard)
	if cluster, err = WithMySQLTier(cluster, standard, "50Gi"); err != nil {
		t.Fatal(err)
	}
	wantDisk("60Gi", "50Gi")
}
