package postgres

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// EXC-945 (plan EXC-764 P6): with the mirror triggers gone nothing fills container_id, so every
// statement in the code that inserts into a container-level table, or a database row, must name it.
func TestEveryInsertIntoAContainerTableNamesContainerId(t *testing.T) {
	tables := append([]string{"database_instances"}, ContainerTables()...)
	insert := regexp.MustCompile(`(?is)INSERT\s+INTO\s+(` + strings.Join(tables, "|") + `)\b[^` + "`" + `]*`)
	root := filepath.Join("..", "..")
	checked := 0
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() && entry.Name() == "testutil" {
			return filepath.SkipDir // fixtures for tests, never run by the server
		}
		if entry.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		body, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		checked += requireInsertsName(t, path, string(body), insert)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if checked < len(tables)-2 {
		t.Fatalf("the guard found only %d inserts: it is not looking in the right place", checked)
	}
}

// requireInsertsName fails for each insert in the file text that leaves out container_id, and answers how many it looked at.
func requireInsertsName(t *testing.T, path, body string, insert *regexp.Regexp) int {
	t.Helper()
	found := insert.FindAllStringSubmatch(body, -1)
	for _, statement := range found {
		if !strings.Contains(statement[0], "container_id") {
			t.Errorf("%s: INSERT INTO %s does not write container_id", path, statement[1])
		}
	}
	return len(found)
}
