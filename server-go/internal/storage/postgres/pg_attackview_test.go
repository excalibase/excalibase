//go:build integration

package postgres

import (
	"context"
	"testing"
	"time"
)

func TestDatabasesByNamespaceNamesTheLiveDatabaseOfEachNamespace(t *testing.T) {
	store := testStore(t)
	mustExec(t, store, `INSERT INTO users (id, username, email, role, active, kind, password_hash) VALUES ('u1','u1','u1@x.test','user',TRUE,'human','x')`)
	mustExec(t, store, `INSERT INTO orgs (id, name, slug, owner_id) VALUES ('o1', 'Org One', 'o1', 'u1')`)
	for _, row := range []struct{ id, name, namespace, status, age string }{
		{"p-old", "first", "a-proj-1", "ACTIVE", "2 days"},
		{"p-new", "second", "a-proj-1", "ACTIVE", "1 day"},
		{"p-gone", "gone", "b-proj-2", "DELETED", "1 day"},
	} {
		mustExec(t, store, `INSERT INTO database_instances (project_id, org_id, owner_id, status, project_name, namespace, storage_size, no_database, created_at)
			VALUES ($1, 'o1', '', $2, $3, $4, '1Gi', FALSE, NOW() - $5::interval)`, row.id, row.status, row.name, row.namespace, row.age)
	}
	mustExec(t, store, `UPDATE database_instances SET documentdb = TRUE WHERE project_id = 'p-new'`)
	got, err := store.AdminConsole().DatabasesByNamespace(context.Background(), []string{"a-proj-1", "b-proj-2", "c-proj-3"})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || len(got["a-proj-1"]) != 2 || got["a-proj-1"][0].ProjectID != "p-old" || got["a-proj-1"][1].ProjectID != "p-new" || got["a-proj-1"][0].OrgName != "Org One" ||
		got["a-proj-1"][0].DocumentDB || !got["a-proj-1"][1].DocumentDB {
		t.Fatalf("got %+v, want both live databases of a-proj-1, oldest first (deleted and unknown namespaces are absent)", got)
	}
}

func TestDatabasesByPortNamesTheHolderOfEachPort(t *testing.T) {
	store := testStore(t)
	mustExec(t, store, `INSERT INTO users (id, username, email, role, active, kind, password_hash) VALUES ('u1','u1','u1@x.test','user',TRUE,'human','x')`)
	mustExec(t, store, `INSERT INTO orgs (id, name, slug, owner_id) VALUES ('o1', 'Org One', 'o1', 'u1')`)
	for _, row := range []struct{ id, kind, status string }{{"p-pg", "POSTGRESQL", "ACTIVE"}, {"p-my", "MYSQL", "ACTIVE"}, {"p-gone", "POSTGRESQL", "DELETED"}} {
		mustExec(t, store, `INSERT INTO database_instances (project_id, org_id, owner_id, status, project_name, namespace, storage_size, no_database, database_type, created_at)
			VALUES ($1, 'o1', '', $2, $1, 'ns-'||$1, '1Gi', FALSE, $3, NOW())`, row.id, row.status, row.kind)
	}
	for id, port := range map[string]int{"p-pg": 30001, "p-my": 30002, "p-gone": 30003} {
		mustExec(t, store, `INSERT INTO database_endpoints (project_id, role, port, public) VALUES ($1, 'postgres', $2, TRUE)`, id, port)
	}
	mustExec(t, store, `UPDATE database_endpoints SET updated_at = NOW() - INTERVAL '3 hours'`)
	mustExec(t, store, `INSERT INTO database_instances (project_id, org_id, owner_id, status, project_name, namespace, storage_size, no_database, created_at)
		VALUES ('p-new', 'o1', '', 'ACTIVE', 'p-new', 'ns-new', '1Gi', FALSE, NOW())`)
	mustExec(t, store, `INSERT INTO database_endpoints (project_id, role, port, public, updated_at) VALUES ('p-new', 'postgres', 30005, TRUE, NOW() - INTERVAL '10 minutes')`)
	got, err := store.AdminConsole().DatabasesByPort(context.Background(), []int{30001, 30002, 30003, 30004, 30005}, time.Now().Add(-time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[30001].ProjectID != "p-pg" || got[30001].MySQL || got[30002].ProjectID != "p-my" || !got[30002].MySQL || got[30001].OrgName != "Org One" {
		t.Fatalf("got %+v, want only the ports of live databases (30003 is a deleted one, 30004 is held by nobody, 30005 was assigned inside the window)", got)
	}
}
