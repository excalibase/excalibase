package postgres

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

const keepDeleteOwed = "only the container delete may write service_backups, and it must keep or delete them through the retained table (EXC-944 B)"

// A write verb aimed at the table, in the two files allowed to read it, is a writer too.
var serviceBackupWrite = regexp.MustCompile(`(?i)(insert\s+into|update|delete\s+from)\s+service_backups`)

// serviceBackupWriters are the files allowed to DELETE from the table. The container delete is the one (it
// moves the rows to retained_service_backups); an insert or update of the table is allowed nowhere here.
//
// What a future backup writer owes this design (EXC-944 B), to be enforced in the PR that adds it:
//   - insert the row with its final location (the purge deletes the object the row names), or, when it
//     updates the location later, lock the container row FOR KEY SHARE in that same transaction so a container
//     delete cannot move the row in between;
//   - put the object key under <kind>/<container id>/ of its own row: the purge refuses any other key;
//   - set a terminal status (COMPLETED or FAILED) once the object is written: the purge refuses any other.
var serviceBackupWriters = map[string]string{
	"pg_service_backups_retained.go": "moves a deleted container's backups to the retained table in the delete's transaction",
}

// serviceBackupReaders only read the table, so a container delete can refuse to trap anyone.
var serviceBackupReaders = map[string]string{
	"pg_container_sweep.go":               "reads the table: a backup holds a marked container until retention clears it",
	"pg_projects.go":                      "refuses a container delete while a backup record belongs to it",
	"pg_service_backups_retained_read.go": "lists a deleted container's held backups to its org, read-only",
	"container_legacy.go":                 "counts a backup record as something a container holds, so an empty container is not deleted under it",
}

// moduleRoot is the Go module the test runs in: the store's package sits three folders below it.
const moduleRoot = "../../.."

// isProductionGoFile says whether a walked path is a non-test Go source file.
func isProductionGoFile(path string, entry fs.DirEntry) bool {
	return !entry.IsDir() && strings.HasSuffix(path, ".go") && !strings.HasSuffix(path, "_test.go")
}

// mayReadServiceBackups says whether a file is one of the known readers, by name and by place.
func mayReadServiceBackups(path string) bool {
	_, named := serviceBackupReaders[filepath.Base(path)]
	return named && strings.Contains(filepath.ToSlash(path), "internal/storage/postgres/")
}

// serviceBackupInsertOrUpdate is a write the keep-or-delete file must never make: it only moves rows out.
var serviceBackupInsertOrUpdate = regexp.MustCompile(`(?i)(insert\s+into|update)\s+service_backups`)

// isKeepDeleteWriter says whether a file is the known writer, by name and by place, and really uses the
// retained table: a writer that moved rows nowhere would drop them.
func isKeepDeleteWriter(path, source string) bool {
	_, named := serviceBackupWriters[filepath.Base(path)]
	return named && strings.Contains(filepath.ToSlash(path), "internal/storage/postgres/") &&
		strings.Contains(source, "retained_service_backups") && !serviceBackupInsertOrUpdate.MatchString(source)
}

// namesServiceBackups finds the table by its whole name, so retained_service_backups alone is not it: the held
// backup writer (pg_held_service_backups.go) writes only the retained table.
var namesServiceBackups = regexp.MustCompile(`(?i)\bservice_backups\b`)

// ownsServiceBackups says whether a file's source breaks the rule: it names the table and is neither the
// keep-or-delete writer nor a known reader that stays read-only.
func ownsServiceBackups(path, source string) bool {
	if !namesServiceBackups.MatchString(source) || isKeepDeleteWriter(path, source) {
		return false
	}
	return !mayReadServiceBackups(path) || serviceBackupWrite.MatchString(source)
}

func TestNoCodeWritesServiceBackupsWithoutAContainerKeepOrDeletePath(t *testing.T) {
	err := filepath.WalkDir(moduleRoot, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil || !isProductionGoFile(path, entry) {
			return walkErr
		}
		source, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if ownsServiceBackups(path, string(source)) {
			t.Errorf("%s names service_backups: %s", path, keepDeleteOwed)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestTheGuardAllowsOnlyTheKeepDeleteWriter(t *testing.T) {
	const write = "DELETE FROM service_backups WHERE container_id = $1"
	const place = "../../../internal/storage/postgres/"
	cases := map[string]struct {
		path, source string
		breaks       bool
	}{
		"the writer using the retained table":  {place + "pg_service_backups_retained.go", write + " INSERT INTO retained_service_backups", false},
		"the writer that also inserts":         {place + "pg_service_backups_retained.go", write + " retained_service_backups INSERT INTO service_backups", true},
		"the writer that drops the rows":       {place + "pg_service_backups_retained.go", write, true},
		"another file writing":                 {place + "pg_other.go", write + " retained_service_backups", true},
		"a reader that starts writing":         {place + "pg_projects.go", write, true},
		"a reader that only reads":             {place + "pg_projects.go", "SELECT 1 FROM service_backups", false},
		"the writer's name in another place":   {"../elsewhere/pg_service_backups_retained.go", write + " retained_service_backups", true},
		"a writer of the retained table only":  {place + "pg_held_service_backups.go", "INSERT INTO retained_service_backups; UPDATE retained_service_backups", false},
		"a held writer that touches the table": {place + "pg_held_service_backups.go", "INSERT INTO retained_service_backups; UPDATE service_backups", true},
	}
	for name, tc := range cases {
		if got := ownsServiceBackups(tc.path, tc.source); got != tc.breaks {
			t.Errorf("%s: breaks the rule = %v, want %v", name, got, tc.breaks)
		}
	}
}
