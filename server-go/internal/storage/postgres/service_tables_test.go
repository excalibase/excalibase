//go:build integration

package postgres

import (
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

func serviceContainer(t *testing.T, store *Store, org string) string {
	t.Helper()
	seedOrg(t, store, org)
	return containerOnly(t, store, org, domain.ProjectActive)
}

func TestServicePausesTakeAnyKindAndKeyOnTheService(t *testing.T) {
	store := testStore(t)
	container := serviceContainer(t, store, "org-sp")
	for _, kind := range []string{"site", "storage", "valkey", "opensearch"} {
		mustExec(t, store, `INSERT INTO service_pauses (org_id, container_id, kind, service_id, service_name) VALUES ('org-sp', $1, $2, $2 || '-1', 'n')`, container, kind)
	}
	if _, err := store.seed().Exec(`INSERT INTO service_pauses (org_id, container_id, kind, service_id) VALUES ('org-sp', $1, 'valkey', 'valkey-1')`, container); err == nil {
		t.Fatal("the same service cannot be paused twice")
	}
	mustExec(t, store, `INSERT INTO service_pauses (org_id, container_id, kind, service_id) VALUES ('org-sp', $1, 'valkey', 'valkey-2')`, container)
	if got := syncInt(t, store, `SELECT count(*) FROM service_pauses WHERE container_id = $1`, container); got != 5 {
		t.Fatalf("rows = %d, want 5", got)
	}
}

func TestServiceTablesRefuseAnUnknownContainerAndAreRestrictedByTheirContainer(t *testing.T) {
	store := testStore(t)
	container := serviceContainer(t, store, "org-st")
	for _, insert := range []string{
		`INSERT INTO service_pauses (org_id, container_id, kind, service_id) VALUES ('org-st', $1, 'valkey', 'v1')`,
		`INSERT INTO service_backups (id, container_id, kind, service_id, status) VALUES ('b1', $1, 'valkey', 'v1', 'COMPLETED')`,
		`INSERT INTO service_metrics (container_id, kind, service_id) VALUES ($1, 'valkey', 'v1')`,
	} {
		if _, err := store.seed().Exec(insert, "prj-unknownaaaa"); err == nil {
			t.Errorf("accepted a row for a container that does not exist: %s", insert)
		}
		mustExec(t, store, insert, container)
	}
	if _, err := store.seed().Exec(`DELETE FROM projects WHERE id = $1`, container); err == nil {
		t.Fatal("a container with service rows cannot be deleted from under them")
	}
	for _, table := range []string{"service_pauses", "service_backups", "service_metrics"} {
		mustExec(t, store, `DELETE FROM `+table)
	}
	mustExec(t, store, `DELETE FROM projects WHERE id = $1`, container)
}

func TestServiceBackupsAndMetricsAreGenericPerService(t *testing.T) {
	store := testStore(t)
	container := serviceContainer(t, store, "org-sg")
	mustExec(t, store, `INSERT INTO service_backups (id, container_id, kind, service_id, type, status, size_bytes, location) VALUES
		('bk-1', $1, 'valkey', 'v1', 'snapshot', 'COMPLETED', 1024, 's3://b/1'),
		('bk-2', $1, 'opensearch', 'o1', 'snapshot', 'RUNNING', 0, '')`, container)
	mustExec(t, store, `INSERT INTO service_metrics (container_id, kind, service_id, cpu_usage_percent, memory_usage_percent, disk_usage_percent, extra) VALUES
		($1, 'valkey', 'v1', 1.5, 20, 3, '{"hits":4}'),
		($1, 'valkey', 'v1', 2.5, 21, 3, '{}')`, container)
	if got := syncInt(t, store, `SELECT count(*) FROM service_backups WHERE container_id = $1 AND kind = 'valkey' AND service_id = 'v1'`, container); got != 1 {
		t.Errorf("backups of one service = %d", got)
	}
	if got := syncInt(t, store, `SELECT count(*) FROM service_metrics WHERE container_id = $1 AND service_id = 'v1'`, container); got != 2 {
		t.Errorf("metric samples of one service = %d", got)
	}
	if _, err := store.seed().Exec(`INSERT INTO service_backups (id, container_id, kind, service_id) VALUES ('bk-1', $1, 'valkey', 'v1')`, container); err == nil {
		t.Error("a backup id is unique")
	}
}

// The new tables carry container_id, never project_id: they are not a second copy of the
// database-level classification.
func TestServiceTablesHaveNoProjectIdColumn(t *testing.T) {
	store := testStore(t)
	got := syncInt(t, store, `SELECT count(*) FROM information_schema.columns
		WHERE table_name IN ('service_pauses', 'service_backups', 'service_metrics') AND column_name = 'project_id'`)
	if got != 0 {
		t.Fatalf("%d project_id columns on service tables", got)
	}
}
