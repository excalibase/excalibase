package service

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

const legacyApplied = `{"id":%q,"sql":"select 1","status":"APPLIED"}`

func writeLegacyRecord(t *testing.T, root, projectID, id, content string) {
	t.Helper()
	dir := filepath.Join(root, "projects", projectID, "migrations")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, id+".json"), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func newHistory(t *testing.T) (*MigrationHistory, *MemoryMigrationHistoryStore, string) {
	t.Helper()
	root := t.TempDir()
	table := NewMemoryMigrationHistoryStore()
	return NewMigrationHistory(table, root), table, root
}

func TestMigrationHistoryRecordsInTheTableNotOnDisk(t *testing.T) {
	history, _, root := newHistory(t)
	rec := &domain.MigrationRecord{ProjectID: "p", Name: "one", SQL: "select 1", Status: "APPLIED"}
	if err := history.Record(context.Background(), time.Now(), rec); err != nil {
		t.Fatal(err)
	}
	if rec.ID == "" {
		t.Fatal("record has no id")
	}
	if _, err := os.Stat(filepath.Join(root, "projects")); !os.IsNotExist(err) {
		t.Fatalf("a record was written under the data dir: %v", err)
	}
	got, err := history.List(context.Background(), "p")
	if err != nil || len(got) != 1 || got[0].ID != rec.ID {
		t.Fatalf("list = %+v, %v", got, err)
	}
}

func TestMigrationHistoryGivesTheSameInstantDistinctOrderedIDs(t *testing.T) {
	history, _, _ := newHistory(t)
	instant := time.Date(2026, 10, 13, 3, 0, 0, 0, time.UTC)
	for _, name := range []string{"first", "second", "third"} {
		if err := history.Record(context.Background(), instant, &domain.MigrationRecord{ProjectID: "p", Name: name}); err != nil {
			t.Fatal(err)
		}
	}
	got, _ := history.List(context.Background(), "p")
	names := []string{}
	for _, rec := range got {
		names = append(names, rec.Name)
	}
	if strings.Join(names, ",") != "first,second,third" {
		t.Fatalf("order = %v", names)
	}
}

func TestMigrationHistoryRecordRefusesWhenEveryIDIsTaken(t *testing.T) {
	history, _, _ := newHistory(t)
	history.table = alwaysTaken{}
	err := history.Record(context.Background(), time.Now(), &domain.MigrationRecord{ProjectID: "p"})
	if err == nil || !strings.Contains(err.Error(), "no free migration id") {
		t.Fatalf("err = %v", err)
	}
}

func TestMigrationHistoryRecordReportsAStoreFailure(t *testing.T) {
	history, _, _ := newHistory(t)
	history.table = failingTable{err: errors.New("db down")}
	if err := history.Record(context.Background(), time.Now(), &domain.MigrationRecord{ProjectID: "p"}); err == nil {
		t.Fatal("a failed insert was not reported")
	}
}

// During a rolling deploy the old pod keeps writing files: both sources are read, one copy of each id.
func TestMigrationHistoryListReadsTheTableAndTheLegacyFilesOnce(t *testing.T) {
	history, table, root := newHistory(t)
	writeLegacyRecord(t, root, "p", "mig-20261001-120000-000000001", `{"id":"mig-20261001-120000-000000001","name":"file-only","status":"APPLIED"}`)
	writeLegacyRecord(t, root, "p", "mig-20261002-120000-000000001", `{"id":"mig-20261002-120000-000000001","name":"file-copy","status":"APPLIED"}`)
	if _, err := table.Insert(context.Background(), domain.MigrationRecord{ID: "mig-20261002-120000-000000001", ProjectID: "p", Name: "table-copy"}); err != nil {
		t.Fatal(err)
	}
	if _, err := table.Insert(context.Background(), domain.MigrationRecord{ID: "mig-20261003-120000-000000001", ProjectID: "p", Name: "table-only"}); err != nil {
		t.Fatal(err)
	}
	got, err := history.List(context.Background(), "p")
	if err != nil {
		t.Fatal(err)
	}
	names := []string{}
	for _, rec := range got {
		names = append(names, rec.Name)
	}
	if strings.Join(names, ",") != "file-only,table-copy,table-only" {
		t.Fatalf("history = %v", names)
	}
}

func TestMigrationHistoryListSkipsAnUnreadableLegacyFileAndIgnoresOtherProjects(t *testing.T) {
	history, _, root := newHistory(t)
	writeLegacyRecord(t, root, "p", "good", `{"id":"good","status":"APPLIED"}`)
	writeLegacyRecord(t, root, "p", "bad", `{not json`)
	writeLegacyRecord(t, root, "other", "other", `{"id":"other"}`)
	got, err := history.List(context.Background(), "p")
	if err != nil || len(got) != 1 || got[0].ID != "good" {
		t.Fatalf("list = %+v, %v", got, err)
	}
}

func TestMigrationHistoryListPassesAStoreFailureOn(t *testing.T) {
	history, _, _ := newHistory(t)
	history.table = failingTable{err: errors.New("db down")}
	if _, err := history.List(context.Background(), "p"); err == nil {
		t.Fatal("a failed read was answered as an empty history")
	}
}

func TestImportLegacyMovesEveryProjectsFilesIntoTheTable(t *testing.T) {
	history, table, root := newHistory(t)
	writeLegacyRecord(t, root, "a", "m1", `{"id":"m1","projectId":"a","sql":"select 1","status":"APPLIED"}`)
	writeLegacyRecord(t, root, "a", "m2", `{"id":"m2","projectId":"a","sql":"select 2","status":"APPLIED"}`)
	writeLegacyRecord(t, root, "b", "m1", `{"id":"m1","projectId":"b","sql":"select 3","status":"FAILED"}`)
	if err := os.WriteFile(filepath.Join(root, "projects", "a", "migrations", "notes.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	n, err := history.ImportLegacy(context.Background())
	if err != nil || n != 3 {
		t.Fatalf("imported %d, %v; want 3", n, err)
	}
	for project, want := range map[string]int{"a": 2, "b": 1} {
		rows, _ := table.List(context.Background(), project)
		if len(rows) != want || rows[0].ProjectID != project {
			t.Errorf("%s rows = %+v", project, rows)
		}
	}
}

func TestImportLegacyRunTwiceIsANoOp(t *testing.T) {
	history, table, root := newHistory(t)
	writeLegacyRecord(t, root, "a", "m1", `{"id":"m1","sql":"select 1","status":"APPLIED"}`)
	if n, err := history.ImportLegacy(context.Background()); err != nil || n != 1 {
		t.Fatalf("first run = %d, %v", n, err)
	}
	if n, err := history.ImportLegacy(context.Background()); err != nil || n != 0 {
		t.Fatalf("second run = %d, %v; want 0", n, err)
	}
	if rows, _ := table.List(context.Background(), "a"); len(rows) != 1 {
		t.Fatalf("rows = %+v", rows)
	}
}

func TestImportLegacyDoesNotOverwriteARowTheTableAlreadyHolds(t *testing.T) {
	history, table, root := newHistory(t)
	writeLegacyRecord(t, root, "a", "m1", `{"id":"m1","name":"from-file","status":"APPLIED"}`)
	_, _ = table.Insert(context.Background(), domain.MigrationRecord{ID: "m1", ProjectID: "a", Name: "from-table"})
	if n, err := history.ImportLegacy(context.Background()); err != nil || n != 0 {
		t.Fatalf("import = %d, %v", n, err)
	}
	if rows, _ := table.List(context.Background(), "a"); rows[0].Name != "from-table" {
		t.Fatalf("row = %+v", rows[0])
	}
}

// A file nobody can read back must not stop provisioning from booting: the readable ones are
// imported, the bad one is moved aside where an operator can look at it, and it is not imported twice.
func TestImportLegacyImportsTheReadableFilesAndQuarantinesTheCorruptOnes(t *testing.T) {
	history, table, root := newHistory(t)
	writeLegacyRecord(t, root, "a", "good", `{"id":"good","status":"APPLIED"}`)
	writeLegacyRecord(t, root, "b", "broken", `{not json`)
	writeLegacyRecord(t, root, "b", "empty", ``)
	n, err := history.ImportLegacy(context.Background())
	if err != nil || n != 1 {
		t.Fatalf("import = %d, %v; want 1 and no error", n, err)
	}
	if rows, _ := table.List(context.Background(), "a"); len(rows) != 1 {
		t.Fatalf("the good file was not imported: %+v", rows)
	}
	for _, name := range []string{"broken", "empty"} {
		if _, err := os.Stat(filepath.Join(root, "projects", "b", "migrations", name+".json")); !os.IsNotExist(err) {
			t.Errorf("%s is still in the history directory: %v", name, err)
		}
		if _, err := os.Stat(filepath.Join(root, "quarantine", "migrations", "b", name+".json")); err != nil {
			t.Errorf("%s was not quarantined: %v", name, err)
		}
	}
	if n, err := history.ImportLegacy(context.Background()); err != nil || n != 0 {
		t.Fatalf("second run = %d, %v", n, err)
	}
}

func TestImportLegacyKeepsBootingWhenAFileCannotBeMovedAside(t *testing.T) {
	history, table, root := newHistory(t)
	writeLegacyRecord(t, root, "a", "good", `{"id":"good"}`)
	writeLegacyRecord(t, root, "a", "broken", `{not json`)
	if err := os.WriteFile(filepath.Join(root, "quarantine"), []byte("a file, so no directory can be made"), 0o600); err != nil {
		t.Fatal(err)
	}
	n, err := history.ImportLegacy(context.Background())
	if err != nil || n != 1 {
		t.Fatalf("import = %d, %v; want the good record and no error", n, err)
	}
	if rows, _ := table.List(context.Background(), "a"); len(rows) != 1 {
		t.Fatalf("rows = %+v", rows)
	}
}

func TestImportLegacyWithNoDataDirIsANoOp(t *testing.T) {
	table := NewMemoryMigrationHistoryStore()
	history := NewMigrationHistory(table, filepath.Join(t.TempDir(), "absent"))
	if n, err := history.ImportLegacy(context.Background()); err != nil || n != 0 {
		t.Fatalf("import = %d, %v", n, err)
	}
}

func TestImportLegacyReportsAnUnreadableProjectDirectory(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "projects", "a"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "projects", "a", "migrations"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := NewMigrationHistory(NewMemoryMigrationHistoryStore(), root).ImportLegacy(context.Background()); err == nil {
		t.Fatal("a migrations path that is a file was skipped")
	}
}

func TestImportLegacyReportsAStoreFailure(t *testing.T) {
	root := t.TempDir()
	writeLegacyRecord(t, root, "a", "m1", `{"id":"m1"}`)
	if _, err := NewMigrationHistory(failingTable{err: errors.New("db down")}, root).ImportLegacy(context.Background()); err == nil {
		t.Fatal("a failed import was not reported")
	}
}

func TestCopyMigrationHistoryGivesTheCopyTheSourcesRecordsOwnedByIt(t *testing.T) {
	history, table, root := newHistory(t)
	writeLegacyRecord(t, root, "src", "m1", `{"id":"m1","projectId":"src","sql":"select 1","status":"APPLIED"}`)
	_, _ = table.Insert(context.Background(), domain.MigrationRecord{ID: "m2", ProjectID: "src", SQL: "select 2"})
	if err := history.CopyMigrationHistory(context.Background(), "src", "dst"); err != nil {
		t.Fatal(err)
	}
	got, _ := history.List(context.Background(), "dst")
	if len(got) != 2 || got[0].ID != "m1" || got[1].ID != "m2" || got[0].ProjectID != "dst" || got[1].ProjectID != "dst" {
		t.Fatalf("copy = %+v", got)
	}
	if source, _ := history.List(context.Background(), "src"); len(source) != 2 || source[0].ProjectID != "src" {
		t.Fatalf("source changed: %+v", source)
	}
}

func TestCopyMigrationHistoryReplacesWhatAnEarlierAttemptLeft(t *testing.T) {
	history, table, _ := newHistory(t)
	_, _ = table.Insert(context.Background(), domain.MigrationRecord{ID: "m1", ProjectID: "src", SQL: "select 1"})
	_, _ = table.Insert(context.Background(), domain.MigrationRecord{ID: "stale", ProjectID: "dst", SQL: "x"})
	for attempt := 0; attempt < 2; attempt++ {
		if err := history.CopyMigrationHistory(context.Background(), "src", "dst"); err != nil {
			t.Fatal(err)
		}
	}
	if got, _ := history.List(context.Background(), "dst"); len(got) != 1 || got[0].ID != "m1" {
		t.Fatalf("copy = %+v", got)
	}
}

func TestCopyMigrationHistoryOfAnEmptySourceLeavesTheCopyEmpty(t *testing.T) {
	history, _, _ := newHistory(t)
	if err := history.CopyMigrationHistory(context.Background(), "src", "dst"); err != nil {
		t.Fatal(err)
	}
	if got, _ := history.List(context.Background(), "dst"); len(got) != 0 {
		t.Fatalf("copy = %+v", got)
	}
}

func TestCopyMigrationHistoryRefusesIDsThatLeaveTheDataDir(t *testing.T) {
	history, _, _ := newHistory(t)
	for _, ids := range [][2]string{{"../x", "dst"}, {"src", "../x"}, {"", "dst"}} {
		if err := history.CopyMigrationHistory(context.Background(), ids[0], ids[1]); err == nil {
			t.Errorf("CopyMigrationHistory(%q, %q) = nil, want a refusal", ids[0], ids[1])
		}
	}
}

func TestCopyMigrationHistoryReportsAStoreFailure(t *testing.T) {
	history, _, _ := newHistory(t)
	history.table = failingTable{err: errors.New("db down")}
	if err := history.CopyMigrationHistory(context.Background(), "src", "dst"); err == nil {
		t.Fatal("a failed copy was not reported")
	}
}

type alwaysTaken struct{ failingTable }

func (alwaysTaken) Insert(context.Context, domain.MigrationRecord) (bool, error) { return false, nil }

type failingTable struct{ err error }

func (f failingTable) SettleRead(context.Context, domain.MigrationRecord, string) (bool, error) {
	return false, f.err
}

func (f failingTable) SaveTransaction(context.Context, string, string, string, string) (bool, error) {
	return false, f.err
}

func (f failingTable) Insert(context.Context, domain.MigrationRecord) (bool, error) {
	return false, f.err
}
func (f failingTable) List(context.Context, string) ([]domain.MigrationRecord, error) {
	return nil, f.err
}
func (f failingTable) ImportAll(context.Context, []domain.MigrationRecord) (int, error) {
	return 0, f.err
}
func (f failingTable) ReplaceAll(context.Context, string, []domain.MigrationRecord) error {
	return f.err
}

func (f failingTable) Get(context.Context, string, string) (*domain.MigrationRecord, error) {
	return nil, f.err
}
func (f failingTable) Settle(context.Context, domain.MigrationRecord) (bool, error) {
	return false, f.err
}
func (f failingTable) Resolve(context.Context, domain.MigrationRecord) (bool, error) {
	return false, f.err
}

func (f failingTable) Heartbeat(context.Context, string, string, time.Time) (bool, error) {
	return false, f.err
}
func (f failingTable) ListRunning(context.Context) ([]domain.MigrationRecord, error) {
	return nil, f.err
}

func testHistory(root string) *MigrationHistory {
	return NewMigrationHistory(NewMemoryMigrationHistoryStore(), root)
}
