//go:build integration

package schema

import (
	"context"
	"encoding/json"
	"testing"
)

// A DATE column is a day, not an instant: it leaves as 2026-01-02, while the
// timestamp columns beside it keep their time (EXC-1104).
func TestIntegration_ScanQueryRowsADateColumnIsADate(t *testing.T) {
	t.Parallel()
	_, appDB, cleanup := setupPG(t)
	defer cleanup()
	ctx := context.Background()

	if _, err := appDB.ExecContext(ctx, `
		CREATE TABLE date_test (id int PRIMARY KEY, d date, ts timestamp, tz timestamptz);
		INSERT INTO date_test VALUES
			(1, '2026-01-02', '2026-01-02 00:00:00', '2026-01-02 00:00:00+00'),
			(2, NULL, NULL, NULL),
			(3, 'infinity', NULL, NULL)`); err != nil {
		t.Fatalf(testSeedFmt, err)
	}

	result, err := NewIntrospector().GetRows(ctx, appDB, "public", "date_test", RowQueryOpts{Sort: "id"})
	if err != nil {
		t.Fatalf(testGetRowsFmt, err)
	}
	assertRowsJSON(t, result.Rows,
		`[[1,"2026-01-02","2026-01-02T00:00:00Z","2026-01-02T00:00:00Z"],[2,null,null,null],[3,"infinity",null,null]]`)
}

// MySQL's pool reads temporal values as text, so its DATE is already a day;
// this keeps it one.
func TestIntegration_MySQLADateColumnIsADate(t *testing.T) {
	t.Parallel()
	single, script := mysqlProject(t)
	ctx := context.Background()

	if _, err := script.ExecContext(ctx, `
		CREATE TABLE date_test (id int PRIMARY KEY, d date, dt datetime);
		INSERT INTO date_test VALUES (1, '2026-01-02', '2026-01-02 00:00:00'), (2, NULL, NULL)`); err != nil {
		t.Fatalf(testSeedFmt, err)
	}

	result, err := NewMySQLCatalog().GetRows(ctx, single, "app", "date_test", RowQueryOpts{Sort: "id"})
	if err != nil {
		t.Fatalf(testGetRowsFmt, err)
	}
	assertRowsJSON(t, result.Rows, `[[1,"2026-01-02","2026-01-02 00:00:00"],[2,null,null]]`)
}

// assertRowsJSON compares rows as the API writes them.
func assertRowsJSON(t *testing.T, rows [][]interface{}, want string) {
	t.Helper()
	got, err := json.Marshal(rows)
	if err != nil {
		t.Fatalf("encode rows: %v", err)
	}
	if string(got) != want {
		t.Errorf("rows = %s, want %s", got, want)
	}
}
