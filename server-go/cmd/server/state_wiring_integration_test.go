//go:build integration

package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/testutil/pgstore"
)

func writeLegacy(t *testing.T, root, project, id, body string) {
	t.Helper()
	dir := filepath.Join(root, "projects", project, "migrations")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, id+".json"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestBuildMigrationHistoryImportsTheOldFilesOnceAndBootsAgainAsANoOp(t *testing.T) {
	store := pgstore.New(t)
	root := t.TempDir()
	writeLegacy(t, root, "proj-a", "mig-20261006-100000-000000001", `{"id":"mig-20261006-100000-000000001","sql":"select 1","status":"APPLIED"}`)
	writeLegacy(t, root, "proj-b", "mig-20261006-100000-000000002", `{"id":"mig-20261006-100000-000000002","sql":"select 2","status":"FAILED"}`)
	cfg := config.AppConfig{StoragePath: root}
	ctx := context.Background()

	for boot := 1; boot <= 2; boot++ {
		history, err := buildMigrationHistory(ctx, cfg, store)
		if err != nil {
			t.Fatalf("boot %d: %v", boot, err)
		}
		for _, project := range []string{"proj-a", "proj-b"} {
			got, err := history.List(ctx, project)
			if err != nil || len(got) != 1 {
				t.Fatalf("boot %d: %s lists %+v, %v; want exactly one record", boot, project, got, err)
			}
		}
	}
	var rows int
	if err := store.DB().QueryRow(`SELECT count(*) FROM migration_history_records`).Scan(&rows); err != nil || rows != 2 {
		t.Fatalf("table holds %d rows (%v), want 2", rows, err)
	}
}

func TestBuildMigrationHistoryFailsBootOnACorruptFile(t *testing.T) {
	store := pgstore.New(t)
	root := t.TempDir()
	writeLegacy(t, root, "proj-a", "mig-corrupt", `{"id": truncated`)
	_, err := buildMigrationHistory(context.Background(), config.AppConfig{StoragePath: root}, store)
	if err == nil || !strings.Contains(err.Error(), "mig-corrupt.json") {
		t.Fatalf("err = %v, want boot to fail naming the corrupt file", err)
	}
}

func TestBuildParameterGroupStoreServesTheTable(t *testing.T) {
	groups, err := buildParameterGroupStore(pgstore.New(t))
	if err != nil || groups == nil {
		t.Fatalf("store = %v, %v", groups, err)
	}
}
