package pgroles

import (
	"strings"
	"testing"
)

// EXC-1371: the helper database is never the project's own, whatever its name.
func TestHelperDatabaseNameIsNeverTheProjectDatabase(t *testing.T) {
	long := strings.Repeat("a", 63)
	for _, db := range []string{"app", "app_shadow", "a", long, long[:56] + "_shadow"} {
		got := HelperDatabaseName(db)
		if got == db || len(got) > 63 || !strings.HasSuffix(got, "_shadow") {
			t.Errorf("HelperDatabaseName(%q) = %q", db, got)
		}
	}
	if got := HelperDatabaseName("app"); got != "app_shadow" {
		t.Errorf("app: %q", got)
	}
}

func TestHelperDatabaseSQLNeverWritesANameIntoTheStatement(t *testing.T) {
	sql := HelperDatabaseSQL("x'; DROP DATABASE app; --", `o"; DROP ROLE app; --`)
	for _, hostile := range []string{"DROP DATABASE app;", "DROP ROLE app"} {
		if strings.Contains(sql, hostile) {
			t.Errorf("name reached the SQL: %s", sql)
		}
	}
}
