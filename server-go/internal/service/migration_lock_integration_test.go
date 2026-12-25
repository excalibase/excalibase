//go:build integration

package service

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/schema"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

const lockedProject = "locked"

// lockedMigrationService is a migration service on a project whose widgets
// table another session holds locked, as live traffic in a long transaction would.
func lockedMigrationService(t *testing.T) (*MigrationService, func()) {
	t.Helper()
	pg := startRolePostgres(t)
	pg.psql(t, "CREATE ROLE excalibase_app LOGIN PASSWORD 'app-pass'; GRANT CREATE ON DATABASE app TO excalibase_app; "+
		"GRANT CREATE, USAGE ON SCHEMA public TO excalibase_app;")
	app := pg.connect(t, "excalibase_app", "app-pass")
	if _, err := app.Exec("CREATE TABLE widgets (id int PRIMARY KEY)"); err != nil {
		t.Fatal(err)
	}
	tx, err := pg.connect(t, "postgres", "p").Begin()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec("LOCK TABLE widgets IN ACCESS EXCLUSIVE MODE"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback() })

	dir := t.TempDir()
	store, err := storage.NewFileSystemStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Create(&domain.DatabaseInstance{ProjectID: lockedProject, Namespace: "ns", Status: "ACTIVE"}); err != nil {
		t.Fatal(err)
	}
	vault := newFakeVault()
	vault.Put("projects/"+lockedProject+"/credentials/excalibase_app", map[string]string{
		"host": pg.host, "port": pg.port, "username": "excalibase_app", "password": "app-pass", "database": "app",
	})
	svc := NewMigrationService(store, vault, testHistory(dir))
	svc.overrides = dsnOverrides{host: pg.host, port: pg.port, sslmode: "disable"}
	svc.WithLockPolicy(schema.LockPolicy{Timeout: 300 * time.Millisecond, Retries: 2, Backoff: 20 * time.Millisecond})
	return svc, func() { _ = tx.Rollback() }
}

// EXC-934: apply_migration behind a lock fails fast, says the table is busy
// and links the guide, in the record MCP shows.
func TestApplyMigration_BehindALockSaysBusyAndLinksTheGuide(t *testing.T) {
	svc, _ := lockedMigrationService(t)

	started := time.Now()
	rec, err := svc.ApplyMigration(context.Background(), lockedProject,
		domain.MigrationRequest{Name: "nickname", SQL: "ALTER TABLE widgets ADD COLUMN nickname text"})
	if err != nil {
		t.Fatal(err)
	}
	if elapsed := time.Since(started); elapsed > 10*time.Second {
		t.Fatalf("the migration hung behind a lock for %s", elapsed)
	}
	if rec.Status != "FAILED" || !strings.Contains(rec.ErrorMessage, "busy") ||
		!strings.Contains(rec.ErrorMessage, schema.PostgresSchemaChangeGuide) || rec.Guide != schema.PostgresSchemaChangeGuide {
		t.Fatalf("got %+v", rec)
	}
}

func TestApplyMigration_RetrySucceedsOnceTheLockIsReleased(t *testing.T) {
	t.Parallel()
	svc, release := lockedMigrationService(t)
	svc.WithLockPolicy(schema.LockPolicy{Timeout: 200 * time.Millisecond, Retries: 10, Backoff: 100 * time.Millisecond})
	time.AfterFunc(500*time.Millisecond, release)

	rec, err := svc.ApplyMigration(context.Background(), lockedProject,
		domain.MigrationRequest{Name: "nickname", SQL: "ALTER TABLE widgets ADD COLUMN nickname text"})
	if err != nil || rec.Status != "APPLIED" {
		t.Fatalf("rec=%+v err=%v", rec, err)
	}
}

// A migration that commits part of its work is never run twice.
func TestApplyMigration_ASelfCommittingScriptIsNotRetried(t *testing.T) {
	svc, _ := lockedMigrationService(t)

	rec, err := svc.ApplyMigration(context.Background(), lockedProject, domain.MigrationRequest{
		Name: "two parts", SQL: "CREATE TABLE once (a int); COMMIT; ALTER TABLE widgets ADD COLUMN nickname text",
	})
	if err != nil || rec.Status != "FAILED" {
		t.Fatalf("rec=%+v err=%v", rec, err)
	}
	if strings.Contains(rec.ErrorMessage, "busy") || rec.Guide != schema.PostgresSchemaChangeGuide {
		t.Errorf("a script that is not retried keeps its own message and gains the guide: %+v", rec)
	}
}

// EXC-969: a flagged migration still runs, and its record carries what the
// checker said and the safe version.
func TestApplyMigration_ReturnsTheCheckersAdviceAndStillRuns(t *testing.T) {
	svc, release := lockedMigrationService(t)
	release()

	rec, err := svc.ApplyMigration(context.Background(), lockedProject,
		domain.MigrationRequest{Name: "index", SQL: "CREATE INDEX widgets_id ON widgets (id)"})
	if err != nil || rec.Status != "APPLIED" {
		t.Fatalf("rec=%+v err=%v", rec, err)
	}
	if len(rec.Advice) != 1 || rec.Advice[0].Code != "index_locks_writes" || rec.SafeSQL != "CREATE INDEX CONCURRENTLY widgets_id ON widgets (id)" {
		t.Errorf("advice=%+v safe=%q", rec.Advice, rec.SafeSQL)
	}
}
