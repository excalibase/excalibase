//go:build integration

package postgres

import "testing"

func TestProjectMembersAreIndexedByContainer(t *testing.T) {
	store := testStore(t)
	var definition string
	err := store.db.QueryRow(`SELECT indexdef FROM pg_indexes WHERE tablename = 'project_members' AND indexname = 'idx_project_members_container'`).Scan(&definition)
	if err != nil {
		t.Fatalf("project_members has no container index: %v", err)
	}
	if definition == "" {
		t.Fatal("the container index has no definition")
	}
	var column string
	err = store.db.QueryRow(`SELECT a.attname FROM pg_index i JOIN pg_class c ON c.oid = i.indexrelid
		JOIN pg_attribute a ON a.attrelid = i.indrelid AND a.attnum = i.indkey[0]
		WHERE c.relname = 'idx_project_members_container'`).Scan(&column)
	if err != nil || column != "container_id" {
		t.Fatalf("index leads with %q (%v), want container_id", column, err)
	}
}
