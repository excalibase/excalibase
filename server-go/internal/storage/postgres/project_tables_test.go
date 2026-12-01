//go:build integration

package postgres

import (
	"sort"
	"strings"
	"testing"
)

// EXC-940: every table with a project_id column is classified, so a new one
// cannot ship without a decision on what it is keyed by.
func TestEveryProjectIdTableIsClassified(t *testing.T) {
	store := testStore(t)
	rows, err := store.db.Query(`SELECT c.table_name FROM information_schema.columns c
		JOIN information_schema.tables t ON t.table_schema = c.table_schema AND t.table_name = c.table_name AND t.table_type = 'BASE TABLE'
		WHERE c.column_name = 'project_id' AND c.table_schema = 'public'`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	found := map[string]bool{}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		found[name] = true
	}
	var unclassified, stale []string
	for name := range found {
		if _, ok := ProjectIDTables[name]; !ok {
			unclassified = append(unclassified, name)
		}
	}
	for name := range ProjectIDTables {
		if !found[name] {
			stale = append(stale, name)
		}
	}
	sort.Strings(unclassified)
	sort.Strings(stale)
	if len(unclassified) > 0 {
		t.Errorf("tables with project_id that are not classified in ProjectIDTables: %s", strings.Join(unclassified, ", "))
	}
	if len(stale) > 0 {
		t.Errorf("ProjectIDTables names tables that do not carry project_id: %s", strings.Join(stale, ", "))
	}
}
