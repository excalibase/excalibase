package postgres

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

const keepDeleteOwed = "a kind now writes service_backups: add the container keep/delete choice, retained table and purge (EXC-944 B) in this PR"

// A write verb aimed at the table, in the two files allowed to read it, is a writer too.
var serviceBackupWrite = regexp.MustCompile(`(?i)(insert\s+into|update|delete\s+from)\s+service_backups`)

// Today nothing writes service_backups, so a container delete can refuse while backups remain
// without trapping anyone. The first code that writes them owes the container keep-or-delete choice.
var serviceBackupReaders = map[string]string{
	"pg_container_sweep.go": "reads the table: a backup holds a marked container until retention clears it",
	"pg_projects.go":        "refuses a container delete while a backup record belongs to it",
	"container_legacy.go":   "counts a backup record as something a container holds, so an empty container is not deleted under it",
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

// ownsServiceBackups says whether a file's source breaks the rule: it names the table and is either
// not a known reader or writes to it.
func ownsServiceBackups(path, source string) bool {
	if !strings.Contains(strings.ToLower(source), "service_backups") {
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
