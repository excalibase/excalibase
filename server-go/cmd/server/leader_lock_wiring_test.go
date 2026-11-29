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

// A stub that always says "I lead" is fine for a unit test and wrong in
// production: with two replicas every loop it guards would run twice.
func TestNoProductionCodeUsesAnAlwaysLeaderStub(t *testing.T) {
	root := filepath.Join("..", "..")
	allowed := filepath.Join(root, "internal", "service", "leadership.go")
	var offenders []string
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") || path == allowed {
			return nil
		}
		file, parseErr := parser.ParseFile(token.NewFileSet(), path, nil, 0)
		if parseErr != nil {
			return parseErr
		}
		ast.Inspect(file, func(n ast.Node) bool {
			if id, ok := n.(*ast.Ident); ok && id.Name == "AlwaysLeader" {
				offenders = append(offenders, path)
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(offenders) > 0 {
		t.Fatalf("AlwaysLeader used outside tests (every replica would lead): %v", offenders)
	}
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
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	var keys []advisoryKey
	for _, path := range files {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		file, parseErr := parser.ParseFile(token.NewFileSet(), path, nil, 0)
		if parseErr != nil {
			t.Fatal(parseErr)
		}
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
