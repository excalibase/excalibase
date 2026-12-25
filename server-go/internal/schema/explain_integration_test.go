//go:build integration

package schema

import (
	"context"
	"fmt"
	"strings"
	"testing"
)

// EXC-739: a plan is asked for to see why a statement is slow. It never runs the statement, never takes ANALYZE,
// and plans under the caller's own role in a read-only transaction.
func TestIntegration_ExplainQueryPlansAndNeverRuns(t *testing.T) {
	t.Parallel()
	_, appDB, cleanup := setupPG(t)
	defer cleanup()
	ctx := context.Background()
	introspector := NewIntrospector()

	plan := introspector.ExplainQuery(ctx, appDB, "SELECT email FROM users WHERE id = 1")
	if plan.Error != "" || len(plan.Rows) == 0 || !strings.Contains(strings.ToLower(fmt.Sprint(plan.Rows[0][0])), "scan") {
		t.Fatalf("plan: %+v", plan)
	}

	// A statement that writes is planned, not run.
	write := introspector.ExplainQuery(ctx, appDB, "INSERT INTO users (email, full_name) VALUES ('plan-only@test.com', 'x')")
	if write.Error != "" && !strings.Contains(write.Error, "read-only") {
		t.Fatalf("a write is planned or refused as read-only: %+v", write)
	}
	var count int
	if err := appDB.QueryRowContext(ctx, "SELECT count(*) FROM users WHERE email = 'plan-only@test.com'").Scan(&count); err != nil || count != 0 {
		t.Fatalf("the planned INSERT ran: %d %v", count, err)
	}

	for _, statement := range []string{
		"EXPLAIN ANALYZE SELECT 1",
		"explain (analyze) delete from users",
		"SELECT 1; DELETE FROM users",
		"COMMIT; DELETE FROM users",
		"SELECT pg_cancel_backend(1)",
		"",
	} {
		if result := introspector.ExplainQuery(ctx, appDB, statement); result.Error == "" {
			t.Errorf("%q was planned: %+v", statement, result)
		}
	}
	if err := appDB.QueryRowContext(ctx, "SELECT count(*) FROM users").Scan(&count); err != nil {
		t.Fatal(err)
	}

	// A parameter takes a generic plan where the server has one, and says so where it does not.
	typo := introspector.ExplainQuery(ctx, appDB, "SELEKT email FROM users WHERE id = $1")
	if typo.Error == "" || strings.Contains(typo.Error, "PostgreSQL 16") {
		t.Errorf("a typo is a syntax error, not a version problem: %+v", typo)
	}
	generic := introspector.ExplainQuery(ctx, appDB, "SELECT email FROM users WHERE id = $1")
	if generic.Error != "" && !strings.Contains(generic.Error, "PostgreSQL 16") {
		t.Errorf("generic plan: %+v", generic)
	}
}
