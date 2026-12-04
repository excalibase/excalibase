//go:build integration

package postgres

import (
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// EXC-947: names given at creation are stored and read back unchanged, and a
// general Update never rewrites them.
func TestInstances_InfraNamesRoundTripAndUpdateLeavesThemAlone(t *testing.T) {
	store := testStore(t)
	inst := instanceRow("proj-infra01", "org-infra")
	inst.Infra = domain.InfraNames{
		ClusterName: "db-cluster", VaultKey: "db-vault", CDCKey: "db-cdc",
		BackupPrefix: "db-backup", SecretPrefix: "db-secret", HostLabel: "db-host",
	}
	if err := store.Create(inst); err != nil {
		t.Fatalf("Create: %v", err)
	}
	inst.Infra = domain.NewInfraNames("db-other")
	if err := store.Update(inst); err != nil {
		t.Fatalf("Update: %v", err)
	}
	got, err := store.FindByProjectID("proj-infra01")
	if err != nil || got == nil {
		t.Fatalf("Find: %v %v", got, err)
	}
	want := domain.InfraNames{
		ClusterName: "db-cluster", VaultKey: "db-vault", CDCKey: "db-cdc",
		BackupPrefix: "db-backup", SecretPrefix: "db-secret", HostLabel: "db-host",
	}
	if got.Infra != want {
		t.Errorf("infra names = %+v, want %+v", got.Infra, want)
	}
}

// A row written without names (an older binary) gets today's derivation.
func TestInstances_RowWithoutNamesIsFilledFromProjectID(t *testing.T) {
	store := testStore(t)
	if err := store.Create(instanceRow("proj-infra02", "org-infra")); err != nil {
		t.Fatalf("Create: %v", err)
	}
	got, err := store.FindByProjectID("proj-infra02")
	if err != nil || got == nil {
		t.Fatalf("Find: %v %v", got, err)
	}
	if want := domain.NewInfraNames("proj-infra02"); got.Infra != want {
		t.Errorf("infra names = %+v, want %+v", got.Infra, want)
	}
}

// Rows that exist before the migration keep exactly today's derivation.
func TestMigrationBackfillsInfraNamesWithTheProjectID(t *testing.T) {
	store := testStore(t)
	if err := store.migrateTo(147); err != nil {
		t.Fatal(err)
	}
	mustExec(t, store, `INSERT INTO database_instances (project_id, org_id, owner_id, status, project_name, namespace, storage_size, no_database)
		VALUES ('proj-legacy1', 'org-1', 'u-1', 'ACTIVE', 'Legacy', 'ns-legacy', '1Gi', FALSE)`)
	if err := store.migrateTo(161); err != nil {
		t.Fatal(err)
	}
	// Read the columns directly: the store's select list names columns a later migration adds.
	var got domain.InfraNames
	if err := store.seed().QueryRow(`SELECT cluster_name, vault_key, cdc_key, backup_prefix, secret_prefix, host_label
		FROM database_instances WHERE project_id = 'proj-legacy1'`).Scan(
		&got.ClusterName, &got.VaultKey, &got.CDCKey, &got.BackupPrefix, &got.SecretPrefix, &got.HostLabel); err != nil {
		t.Fatalf("read the backfilled names: %v", err)
	}
	if want := domain.NewInfraNames("proj-legacy1"); got != want {
		t.Errorf("backfilled names = %+v, want %+v", got, want)
	}
}
