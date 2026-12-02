//go:build integration

package postgres

import (
	"strings"
	"testing"
)

// The add-member lookup is WHERE container_id = $1 AND user_id = $2, so the index
// leads with the container and then the user.
func TestProjectMembersAreIndexedByContainerAndUser(t *testing.T) {
	store := testStore(t)
	var columns string
	var valid bool
	err := store.db.QueryRow(`SELECT string_agg(a.attname, ',' ORDER BY k.ord), bool_and(i.indisvalid)
		FROM pg_index i
		JOIN pg_class c ON c.oid = i.indexrelid
		CROSS JOIN LATERAL unnest(i.indkey::int2[]) WITH ORDINALITY AS k(attnum, ord)
		JOIN pg_attribute a ON a.attrelid = i.indrelid AND a.attnum = k.attnum
		WHERE c.relname = 'idx_project_members_container'`).Scan(&columns, &valid)
	if err != nil || columns == "" {
		t.Fatalf("project_members has no container index: %q %v", columns, err)
	}
	if want := "container_id,user_id"; !strings.EqualFold(columns, want) {
		t.Fatalf("index columns %q, want %q", columns, want)
	}
	if !valid {
		t.Fatal("the container index is not valid")
	}
}
