package postgres

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Every code path that deletes a project container must also deal with its credit pause rows, which
// the foreign key would otherwise let refuse the delete. A new path fails this test until it is added
// here with the reason it is safe, or it clears the rows like the two writer methods do.
var projectDeletePaths = map[string]string{
	"pg_projects.go":        "DeleteProject and DeleteEmptyProject clear the pause rows in the same transaction",
	"pg_container_sweep.go": "the sweep removes a marked container only while no pause row holds it; finish-teardown clears them first",
	"container_t4_gen.go":   "the T3 delete trigger also runs on Store.Delete, the database teardown, which is not a v2 writer; a pause row makes its container delete fail, the trigger records a sync error and the container stays ACTIVE, so nothing is lost",
}

func TestEveryProjectContainerDeleteIsKnownToHandlePauseRows(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		source, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		if _, known := projectDeletePaths[file]; !known && strings.Contains(strings.ToLower(string(source)), "delete from projects") {
			t.Errorf("%s deletes project containers: clear their service_pauses rows in the same transaction, or add the file to projectDeletePaths with the reason", file)
		}
	}
	for file := range projectDeletePaths {
		source, err := os.ReadFile(file)
		if err != nil || !strings.Contains(strings.ToLower(string(source)), "delete from projects") {
			t.Errorf("%s is listed as a project delete path but no longer deletes projects: remove it from projectDeletePaths", file)
		}
	}
}
