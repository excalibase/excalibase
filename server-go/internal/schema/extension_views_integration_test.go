//go:build integration

package schema

import (
	"context"
	"testing"
)

// A new database has the views of pg_stat_statements in public; they are the
// platform's, not the tables the person made (EXC-1035 U9).
func TestIntegration_GetTables_LeavesOutExtensionViews(t *testing.T) {
	t.Parallel()
	superDB, appDB, cleanup := setupPG(t)
	defer cleanup()
	ctx := context.Background()
	if _, err := superDB.ExecContext(ctx, `
		CREATE EXTENSION pg_stat_statements;
		CREATE VIEW order_totals AS SELECT user_id, sum(total) FROM orders GROUP BY user_id;
		GRANT SELECT ON ALL TABLES IN SCHEMA public TO PUBLIC`); err != nil {
		t.Fatal(err)
	}

	tables, err := NewIntrospector().GetTables(ctx, appDB, "public")
	if err != nil {
		t.Fatal(err)
	}
	listed := map[string]bool{}
	for _, table := range tables {
		listed[table.Name] = true
	}
	for _, name := range []string{"pg_stat_statements", "pg_stat_statements_info"} {
		if listed[name] {
			t.Errorf("%s belongs to an extension and was listed", name)
		}
	}
	for _, name := range []string{"users", "orders", "order_totals"} {
		if !listed[name] {
			t.Errorf("%s is the person's own and is missing from %v", name, listed)
		}
	}
}
