package pgkeepalive

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// opensPostgres matches the calls that make a lib/pq connection or pool.
var opensPostgres = regexp.MustCompile(`\b(sql\.Open|pq\.NewConnector|pq\.Open|pq\.NewListener|pq\.DialOpen|pq\.NewDialListener|pgonce\.NewConnector)\(`)

// allowedOpeners are the only files that may open a Postgres connection:
// all three dial through this package's net dialer (EXC-1043). The seed pool is a
// test helper that is never part of a running server.
var allowedOpeners = map[string]bool{
	"pkg/pgonce/pgonce.go":                                true, // dials through the dialer its caller gives
	"internal/pgkeepalive/pgkeepalive.go":                 true,
	"internal/projectdb/io_deadline.go":                   true,
	"internal/sshtunnel/listen.go":                        true,
	"internal/storage/postgres/container_test_support.go": true,
}

// EXC-1043: a path that opens Postgres without the dead-peer dialer would wait
// about 16 minutes on a server that vanished. Adding one must be a decision,
// not an accident.
func TestNoPathOpensPostgresOutsideTheDeadPeerDialer(t *testing.T) {
	root := filepath.Join("..", "..")
	var offenders []string
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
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
		if opensPostgres.Match(source) && !allowedOpeners[rel] {
			offenders = append(offenders, rel)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(offenders) > 0 {
		t.Errorf("these files open Postgres outside pgkeepalive.NetDialer: %v", offenders)
	}
}
