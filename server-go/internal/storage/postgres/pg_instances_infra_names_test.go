//go:build integration

package postgres

import (
	"errors"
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
	ownServer(t)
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

// A row whose stored names went missing must never reach code that builds
// object names from them: lists skip it and log, a lookup of it fails.
func TestInstances_ARowWithoutStoredNamesIsSkippedAndNeverServed(t *testing.T) {
	store := testStore(t)
	for _, id := range []string{"proj-named01", "proj-nameless"} {
		inst := instanceRow(id, "org-names")
		inst.OwnerID = "u-names"
		if err := store.Create(inst); err != nil {
			t.Fatalf("Create %s: %v", id, err)
		}
	}
	mustExec(t, store, `UPDATE database_instances SET cluster_name = '' WHERE project_id = 'proj-nameless'`)

	all, err := store.FindAll()
	if err != nil {
		t.Fatalf("FindAll must survive one bad row: %v", err)
	}
	if len(all) != 1 || all[0].ProjectID != "proj-named01" {
		t.Errorf("FindAll = %d rows, want only proj-named01", len(all))
	}
	owned, err := store.FindByOwner("u-names")
	if err != nil || len(owned) != 1 {
		t.Errorf("FindByOwner = %d rows, err %v; want only the named one", len(owned), err)
	}
	if _, err := store.FindByProjectID("proj-nameless"); !errors.Is(err, domain.ErrInfraNamesMissing) {
		t.Errorf("FindByProjectID err = %v, want ErrInfraNamesMissing", err)
	}
}

type namesObserverSpy struct{ missing, present []string }

func (s *namesObserverSpy) Missing(id string) { s.missing = append(s.missing, id) }
func (s *namesObserverSpy) Present(id string) { s.present = append(s.present, id) }

// The store itself (not a test double) tells the observer which rows it skipped,
// including those it skipped before the observer was installed.
func TestInstances_StoreReportsNamelessRowsToTheObserver(t *testing.T) {
	store := testStore(t)
	for _, id := range []string{"proj-okname01", "proj-badname01"} {
		inst := instanceRow(id, "org-obs")
		if err := store.Create(inst); err != nil {
			t.Fatalf("Create %s: %v", id, err)
		}
	}
	mustExec(t, store, `UPDATE database_instances SET vault_key = '' WHERE project_id = 'proj-badname01'`)
	if _, err := store.FindAll(); err != nil {
		t.Fatal(err)
	}

	spy := &namesObserverSpy{}
	store.ObserveInfraNames(spy)
	if len(spy.missing) != 1 || spy.missing[0] != "proj-badname01" {
		t.Fatalf("replayed %v, want proj-badname01", spy.missing)
	}
	if _, err := store.FindAll(); err != nil {
		t.Fatal(err)
	}
	if len(spy.present) != 1 || spy.present[0] != "proj-okname01" {
		t.Errorf("present %v, want proj-okname01", spy.present)
	}
}

func TestInstances_NamelessProjectIDsListsTheOrgsSkippedRows(t *testing.T) {
	store := testStore(t)
	for _, id := range []string{"proj-n1", "proj-n2", "proj-n3"} {
		if err := store.Create(instanceRow(id, "org-nl")); err != nil {
			t.Fatal(err)
		}
	}
	mustExec(t, store, `UPDATE database_instances SET host_label = '' WHERE project_id = 'proj-n2'`)
	ids, err := store.NamelessProjectIDs("org-nl")
	if err != nil || len(ids) != 1 || ids[0] != "proj-n2" {
		t.Errorf("NamelessProjectIDs = %v, %v; want [proj-n2]", ids, err)
	}
	if other, _ := store.NamelessProjectIDs("org-else"); len(other) != 0 {
		t.Errorf("another org got %v", other)
	}
}
