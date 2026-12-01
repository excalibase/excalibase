//go:build integration

package postgres

import (
	"context"
	"testing"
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
	got, err := store.AdminConsole().DatabasesByNamespace(context.Background(), []string{"a-proj-1", "b-proj-2", "c-proj-3"})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got["a-proj-1"].ProjectID != "p-old" || got["a-proj-1"].OrgName != "Org One" || got["a-proj-1"].Name != "first" {
		t.Fatalf("got %+v, want only a-proj-1 -> p-old (deleted and unknown namespaces are absent)", got)
	}
}
