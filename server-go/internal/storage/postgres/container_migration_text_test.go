package postgres

import (
	"regexp"
	"strings"
	"testing"
)

const containerMigrationFile = "migrations/000139_projects_containers.up.sql"

func containerMigrationSQL(t *testing.T) string {
	t.Helper()
	body, err := migrationsFS.ReadFile(containerMigrationFile)
	if err != nil {
		t.Fatalf("read %s: %v", containerMigrationFile, err)
	}
	return regexp.MustCompile(`(?m)--.*$`).ReplaceAllString(string(body), "")
}

// A trigger is created before its backfill, in the same transaction (plan
// section 4, review M4): the CREATE TRIGGER lock blocks writers, so nothing
// committed between the backfill snapshot and the trigger is lost.
func TestTriggerCreatedBeforeBackfill(t *testing.T) {
	sql := containerMigrationSQL(t)
	found := regexp.MustCompile(`UPDATE database_instances( \w+)? SET container_id`).FindStringIndex(sql)
	if found == nil {
		t.Fatal("the migration has no backfill of database_instances.container_id")
	}
	backfill := found[0]
	for _, trigger := range []string{"dbi_t1_container_insert", "dbi_t2_container_update", "dbi_t3_container_delete"} {
		created := strings.Index(sql, "CREATE TRIGGER "+trigger)
		if created < 0 {
			t.Fatalf("trigger %s is not created", trigger)
		}
		if created > backfill {
			t.Errorf("trigger %s is created after the backfill", trigger)
		}
	}
	for _, table := range []string{"CREATE TABLE IF NOT EXISTS projects", "CREATE TABLE IF NOT EXISTS container_sync_errors"} {
		if at := strings.Index(sql, table); at < 0 || at > backfill {
			t.Errorf("%q must come before the backfill", table)
		}
	}
	if regexp.MustCompile(`(?i)\b(BEGIN|COMMIT|ROLLBACK)\s*;`).MatchString(sql) {
		t.Error("the migration is one implicit transaction: no explicit BEGIN or COMMIT")
	}
}

// R1 refuses before it changes anything.
func TestPrjCheckRunsBeforeAnyChange(t *testing.T) {
	sql := containerMigrationSQL(t)
	refusal := strings.Index(sql, "prj-")
	firstChange := strings.Index(sql, "CREATE TABLE")
	if refusal < 0 || refusal > firstChange {
		t.Errorf("the prj- id check (at %d) must come before the first CREATE TABLE (at %d)", refusal, firstChange)
	}
}
