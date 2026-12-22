package mysqlkeepalive

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

var buildsMySQLConfig = regexp.MustCompile(`mysql\.NewConfig\(\)`)

// builders are the only files that build a MySQL connection config, and both
// set Net to DialName (EXC-1043).
var builders = map[string]bool{
	"internal/projectdb/mysql.go":           true,
	"internal/service/mysql_credentials.go": true,
}

// A path that builds a MySQL config without the dead-peer dialer would wait
// about 16 minutes on a server that vanished.
func TestNoPathBuildsMySQLConfigOutsideTheDeadPeerDialer(t *testing.T) {
	root := filepath.Join("..", "..")
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		source, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if buildsMySQLConfig.Match(source) {
			if !builders[rel] {
				t.Errorf("%s builds a MySQL config outside the allowed files", rel)
			} else if !strings.Contains(string(source), "mysqlkeepalive.DialName") {
				t.Errorf("%s builds a MySQL config without mysqlkeepalive.DialName", rel)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
