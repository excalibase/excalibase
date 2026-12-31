package pgonce_test

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// raw matches every way to open lib/pq that would let database/sql send a statement twice.
var raw = regexp.MustCompile(`\b(sql\.Open|pq\.NewConnector|pq\.Open|pq\.DialOpen|pq\.NewListener|pq\.NewDialListener)\(`)

var allowed = map[string]string{
	"server-go/pkg/pgonce/pgonce.go":                                "the one home",
	"server-go/internal/sshtunnel/listen.go":                        "listens, writes nothing",
	"server-go/internal/storage/postgres/container_test_support.go": "test seeds",
}

func TestEveryPostgresPoolSendsOnce(t *testing.T) {
	root := filepath.Join("..", "..", "..")
	for _, module := range []string{"server-go", "excalibase-vault"} {
		seen := 0
		err := filepath.WalkDir(filepath.Join(root, module), func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return err
			}
			seen++
			source, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			rel, _ := filepath.Rel(root, path)
			if raw.Match(source) && allowed[filepath.ToSlash(rel)] == "" {
				t.Errorf("%s opens Postgres past pgonce: a lost answer would send its writes twice", rel)
			}
			return nil
		})
		if err != nil || seen == 0 {
			t.Fatal(module, seen, err)
		}
	}
}
