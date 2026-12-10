package pgroles

import (
	"strings"
	"testing"
)

const testPreviewID = "0b7f2c1e-9a4d-4f6b-8c3a-1d2e3f4a5b6c"

func TestPreviewReaderRoleIsNamedFromTheIDAndReserved(t *testing.T) {
	role, err := PreviewReaderRole(testPreviewID)
	if err != nil {
		t.Fatalf("PreviewReaderRole: %v", err)
	}
	if role != "excalibase_preview_0b7f2c1e9a4d4f6b8c3a1d2e3f4a5b6c" {
		t.Errorf("role = %q", role)
	}
	if !IsReserved(role) {
		t.Error("a project's owner could create or drop a preview's login")
	}
}

func TestPreviewReaderRoleRefusesAnIDThatIsNotAUUID(t *testing.T) {
	for _, id := range []string{"", "x'; DROP ROLE postgres; --", "0B7F2C1E-9A4D-4F6B-8C3A-1D2E3F4A5B6C", testPreviewID + "0"} {
		if _, err := PreviewReaderRole(id); err == nil {
			t.Errorf("%q gave a role name", id)
		}
	}
}

func TestPreviewReaderRoleSQLMakesAReadOnlyMemberOfTheReader(t *testing.T) {
	role, _ := PreviewReaderRole(testPreviewID)
	sql := PreviewReaderRoleSQL(role, "SCRAM-SHA-256$verifier")
	for _, want := range []string{
		"default_transaction_read_only = on",
		"NOSUPERUSER NOCREATEDB NOCREATEROLE INHERIT NOREPLICATION NOBYPASSRLS CONNECTION LIMIT 5",
		"WITH INHERIT TRUE, SET FALSE",
		"'" + ReaderRole + "'",
		"session_user LIKE 'excalibase\\_preview\\_%'",
	} {
		if !strings.Contains(sql, want) {
			t.Errorf("the SQL lacks %q", want)
		}
	}
	for _, never := range []string{"SCRAM-SHA-256$verifier", role, "GRANT SELECT", "excalibase_app", "OWNER TO excalibase"} {
		if strings.Contains(sql, never) {
			t.Errorf("the SQL holds %q in the clear", never)
		}
	}
}

func TestPreviewReaderRoleSQLRefusesAProjectWithoutAReader(t *testing.T) {
	sql := PreviewReaderRoleSQL("excalibase_preview_x", "v")
	if !strings.Contains(sql, "to_regrole(reader_role) IS NULL") || !strings.Contains(sql, "the project has no read-only login") {
		t.Error("a project with no reader would get a login that reads nothing, silently")
	}
}

func TestPreviewReaderRevokeSQLCutsSessionsAndDropsTheRole(t *testing.T) {
	sql := PreviewReaderRevokeSQL("excalibase_preview_x")
	for _, want := range []string{"NOLOGIN", "pg_terminate_backend", "DROP OWNED BY", "DROP ROLE", "IF to_regrole(preview_role) IS NULL"} {
		if !strings.Contains(sql, want) {
			t.Errorf("the revoke SQL lacks %q", want)
		}
	}
	if strings.Contains(sql, "'excalibase_preview_x'") {
		t.Error("the role name is written in the clear")
	}
}

// The reader's own SQL carries the same function, so a project that registers after previews exist is covered.
func TestReaderRoleSQLRefusesPreviewLoginsDDLToo(t *testing.T) {
	sql := ReaderRoleSQL("shop_owner", "pw")
	if !strings.Contains(sql, "session_user LIKE 'excalibase\\_preview\\_%'") || strings.Contains(sql, "{{") {
		t.Error("the DDL trigger does not cover preview logins, or a placeholder was left")
	}
}

func TestPreviewReaderPurgeSQLDropsEveryPreviewLoginButTheKept(t *testing.T) {
	sql, err := PreviewReaderPurgeSQL([]string{testPreviewID})
	if err != nil {
		t.Fatalf("PreviewReaderPurgeSQL: %v", err)
	}
	for _, want := range []string{"LIKE 'excalibase\\_preview\\_%'", "NOLOGIN", "pg_terminate_backend", "DROP OWNED BY", "DROP ROLE", "<> ALL"} {
		if !strings.Contains(sql, want) {
			t.Errorf("the purge SQL lacks %q", want)
		}
	}
	if !strings.Contains(sql, "'excalibase_preview_0b7f2c1e9a4d4f6b8c3a1d2e3f4a5b6c'") {
		t.Error("the kept login is not named")
	}
}

func TestPreviewReaderPurgeSQLWithNoneKeptKeepsNothing(t *testing.T) {
	sql, err := PreviewReaderPurgeSQL(nil)
	if err != nil || !strings.Contains(sql, "ARRAY[]::text[]") {
		t.Fatalf("sql %q, err %v", sql, err)
	}
}

func TestPreviewReaderPurgeSQLRefusesAKeptIDThatIsNotAUUID(t *testing.T) {
	if _, err := PreviewReaderPurgeSQL([]string{"x'; DROP ROLE postgres; --"}); err == nil {
		t.Fatal("a bad id reached the SQL")
	}
}

func TestPreviewReaderLockSQLClosesEveryLoginButTheKeptWithoutDroppingAny(t *testing.T) {
	sql, err := PreviewReaderLockSQL([]string{testPreviewID})
	if err != nil {
		t.Fatalf("PreviewReaderLockSQL: %v", err)
	}
	for _, want := range []string{"excalibase_preview_lock", "NOLOGIN", "pg_terminate_backend", "<> ALL", "'excalibase_preview_0b7f2c1e9a4d4f6b8c3a1d2e3f4a5b6c'"} {
		if !strings.Contains(sql, want) {
			t.Errorf("the lock SQL lacks %q", want)
		}
	}
	for _, refused := range []string{"DROP OWNED", "DROP ROLE"} {
		if strings.Contains(sql, refused) {
			t.Errorf("the lock SQL runs %q, which depends on the database it runs in", refused)
		}
	}
	if _, err := PreviewReaderLockSQL([]string{"x'; --"}); err == nil {
		t.Fatal("a bad id reached the SQL")
	}
}
