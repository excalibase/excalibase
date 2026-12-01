package main

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/storage"
)

const serverGoRoot = "../.."

// productionFiles parses every non-test Go file of the provisioning module.
func productionFiles(t *testing.T) map[string]*ast.File {
	t.Helper()
	files := map[string]*ast.File{}
	err := filepath.WalkDir(serverGoRoot, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return walkErr
		}
		file, parseErr := parser.ParseFile(token.NewFileSet(), path, nil, 0)
		if parseErr != nil {
			return parseErr
		}
		files[filepath.ToSlash(path)] = file
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(files) < 100 {
		t.Fatalf("parsed %d production files: the scan is not reading the module", len(files))
	}
	return files
}

// A stub that always says "I lead" is fine for a unit test and wrong in
// production: with two replicas every loop it guards would run twice.
func TestNoProductionCodeUsesAnAlwaysLeaderStub(t *testing.T) {
	var offenders []string
	for path, file := range productionFiles(t) {
		if path == "../../internal/service/leadership.go" {
			continue
		}
		ast.Inspect(file, func(n ast.Node) bool {
			if id, ok := n.(*ast.Ident); ok && id.Name == "AlwaysLeader" {
				offenders = append(offenders, path)
			}
			return true
		})
	}
	if len(offenders) > 0 {
		t.Fatalf("AlwaysLeader used outside tests (every replica would lead): %v", offenders)
	}
}

// Renaming the stub is no way round the rule above: any production type that
// can be handed to a leader election, other than the Postgres locks and the
// two listed here, is a lock the database does not arbitrate.
var leaderLockImplementations = map[string]bool{
	"../../internal/service/leadership.go:AlwaysLeader": true, // never constructed outside tests (rule above)
	"../../cmd/server/leader_lock.go:noLeader":          true, // never leads
	// The tests' stand-in for the database's key space; only _test.go files import it.
	"../../internal/testutil/locktest/locktest.go:keyLock": true,
}

func TestNoProductionTypeImplementsALeaderLockOutsideThePostgresStore(t *testing.T) {
	var offenders []string
	for path, file := range productionFiles(t) {
		if strings.HasPrefix(path, "../../internal/storage/postgres/") {
			continue
		}
		for _, name := range acquireReceivers(file) {
			if key := path + ":" + name; !leaderLockImplementations[key] {
				offenders = append(offenders, key)
			}
		}
	}
	if len(offenders) > 0 {
		t.Fatalf("types that implement storage.LeaderLock without the database: %v", offenders)
	}
}

// acquireReceivers names the types with an Acquire(context.Context) method that
// answers a lease, a bool and an error: the shape of storage.LeaderLock.
func acquireReceivers(file *ast.File) []string {
	var names []string
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Recv == nil || fn.Name.Name != "Acquire" || fn.Type.Results == nil || len(fn.Type.Results.List) != 3 {
			continue
		}
		names = append(names, receiverName(fn.Recv.List[0].Type))
	}
	return names
}

func receiverName(expr ast.Expr) string {
	switch typed := expr.(type) {
	case *ast.StarExpr:
		return receiverName(typed.X)
	case *ast.Ident:
		return typed.Name
	}
	return "?"
}

type leaderStore struct {
	storage.PlatformStore
	asked []int64
}

func (s *leaderStore) LeaderLock(key int64) storage.LeaderLock {
	s.asked = append(s.asked, key)
	return neverLeads{}
}

type neverLeads struct{}

func (neverLeads) Acquire(context.Context) (storage.LeaderLease, bool, error) {
	return nil, false, nil
}

func TestLeaderLockUsesTheStoresSharedSessionForEveryKey(t *testing.T) {
	store := &leaderStore{}
	lock := leaderLock(store, 42)
	if _, leads, err := lock.Acquire(context.Background()); leads || err != nil {
		t.Fatalf("lock came from the store; leads=%v err=%v", leads, err)
	}
	if len(store.asked) != 1 || store.asked[0] != 42 {
		t.Fatalf("store asked for %v, want [42]", store.asked)
	}
}

func TestLeaderLockWithoutAStoreNeverLeads(t *testing.T) {
	_, leads, err := leaderLock(nil, 42).Acquire(context.Background())
	if leads || err != nil {
		t.Fatalf("no store must mean no leader, got leads=%v err=%v", leads, err)
	}
}

// Two loops on one advisory key mean only one of them ever runs.
func TestEveryLeaderLockKeyIsDistinctAndPositive(t *testing.T) {
	seen := map[string]string{}
	for _, key := range advisoryKeyDeclarations(t) {
		value, convErr := strconv.ParseInt(strings.ReplaceAll(key.literal, "_", ""), 0, 64)
		if convErr != nil || value <= 0 {
			t.Errorf("%s is not a positive advisory key", key.name)
		}
		if other, dup := seen[key.literal]; dup {
			t.Errorf("%s and %s share advisory key %s", key.name, other, key.literal)
		}
		seen[key.literal] = key.name
	}
	if len(seen) < 25 {
		t.Fatalf("found %d advisory keys, expected at least 25: the scan is not reading them", len(seen))
	}
}

type advisoryKey struct{ name, literal string }

// advisoryKeyDeclarations lists every `...LockID` constant with a literal value in non-test files.
func advisoryKeyDeclarations(t *testing.T) []advisoryKey {
	t.Helper()
	var keys []advisoryKey
	for _, file := range productionFiles(t) {
		ast.Inspect(file, func(n ast.Node) bool {
			if key, ok := advisoryKeyOf(n); ok {
				keys = append(keys, key)
			}
			return true
		})
	}
	return keys
}

func advisoryKeyOf(n ast.Node) (advisoryKey, bool) {
	spec, ok := n.(*ast.ValueSpec)
	if !ok || len(spec.Names) != 1 || len(spec.Values) != 1 || !strings.HasSuffix(spec.Names[0].Name, "LockID") {
		return advisoryKey{}, false
	}
	lit, ok := spec.Values[0].(*ast.BasicLit)
	if !ok {
		return advisoryKey{}, false
	}
	return advisoryKey{name: spec.Names[0].Name, literal: lit.Value}, true
}

func usesIdent(file *ast.File, name string) bool {
	found := false
	ast.Inspect(file, func(n ast.Node) bool {
		if id, ok := n.(*ast.Ident); ok && id.Name == name {
			found = true
		}
		return !found
	})
	return found
}
