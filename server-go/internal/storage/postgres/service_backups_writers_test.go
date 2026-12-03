package postgres

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Today nothing writes service_backups, so a container delete can refuse while backups remain
// without trapping anyone. The first code that writes them owes the container keep-or-delete choice.
var serviceBackupReaders = map[string]string{
	"pg_container_sweep.go": "reads the table: a backup holds a marked container until retention clears it",
	"pg_projects.go":        "refuses a container delete while a backup record belongs to it",
}

func TestNoCodeWritesServiceBackupsWithoutAContainerKeepOrDeletePath(t *testing.T) {
	for _, root := range []string{"../..", "../../../cmd"} {
		err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
			if walkErr != nil || entry.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return walkErr
			}
			source, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			_, known := serviceBackupReaders[filepath.Base(path)]
			if strings.Contains(strings.ToLower(string(source)), "service_backups") && !(known && strings.Contains(path, "storage/postgres")) {
				t.Errorf("%s names service_backups: a kind now writes service_backups: add the container keep/delete choice, retained table and purge (EXC-944 B) in this PR", path)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}
