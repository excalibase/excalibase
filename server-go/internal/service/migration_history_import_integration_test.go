//go:build integration

package service

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	pgstore "github.com/excalibase/provisioning-poc/internal/storage/postgres"
	tpg "github.com/excalibase/provisioning-poc/internal/testutil/pgstore"
)

func TestImportLegacyIntoPostgresRunsTwiceAsANoOpAndQuarantinesACorruptFile(t *testing.T) {
	store := tpg.New(t)
	root := t.TempDir()
	writeLegacyRecord(t, root, "proj-a", "mig-20261006-100000-000000001", `{"id":"mig-20261006-100000-000000001","sql":"select 1","status":"APPLIED"}`)
	writeLegacyRecord(t, root, "proj-b", "mig-20261006-100000-000000002", `{"id":"mig-20261006-100000-000000002","sql":"select 2","status":"FAILED"}`)
	writeLegacyRecord(t, root, "proj-b", "mig-empty", ``)
	history := NewMigrationHistory(pgstore.NewMigrationHistoryTable(store), root)
	ctx := context.Background()

	for boot, want := range []int{2, 0} {
		n, err := history.ImportLegacy(ctx)
		if err != nil || n != want {
			t.Fatalf("boot %d imported %d, %v; want %d", boot+1, n, err, want)
		}
	}
	var rows int
	if err := store.DB().QueryRow(`SELECT count(*) FROM migration_history_records`).Scan(&rows); err != nil || rows != 2 {
		t.Fatalf("table holds %d rows (%v), want 2", rows, err)
	}
	if _, err := os.Stat(filepath.Join(root, "quarantine", "migrations", "proj-b", "mig-empty.json")); err != nil {
		t.Fatalf("the empty file was not quarantined: %v", err)
	}
	got, err := history.List(ctx, "proj-b")
	if err != nil || len(got) != 1 {
		t.Fatalf("proj-b lists %+v, %v", got, err)
	}
}
