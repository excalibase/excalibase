package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// unboundedServers says where a file serves HTTP without both header limits (EXC-1449).
func unboundedServers(set *token.FileSet, file *ast.File) []string {
	found := []string{}
	ast.Inspect(file, func(node ast.Node) bool {
		if node != nil && (unboundedLiteral(node) || servesWithDefaults(node)) {
			found = append(found, set.Position(node.Pos()).String())
		}
		return true
	})
	return found
}

// unboundedLiteral is an http.Server that leaves one of the two limits out.
func unboundedLiteral(node ast.Node) bool {
	literal, ok := node.(*ast.CompositeLit)
	if !ok {
		return false
	}
	kind, ok := literal.Type.(*ast.SelectorExpr)
	if !ok || !isHTTP(kind, "Server") {
		return false
	}
	keys := []string{}
	for _, element := range literal.Elts {
		if pair, ok := element.(*ast.KeyValueExpr); ok {
			if key, ok := pair.Key.(*ast.Ident); ok {
				keys = append(keys, key.Name)
			}
		}
	}
	return !slices.Contains(keys, "MaxHeaderBytes") || !slices.Contains(keys, "ReadHeaderTimeout")
}

// servesWithDefaults is a call that serves with a server of its own, which has Go's defaults.
func servesWithDefaults(node ast.Node) bool {
	call, ok := node.(*ast.CallExpr)
	if !ok {
		return false
	}
	selector, ok := call.Fun.(*ast.SelectorExpr)
	return ok && slices.ContainsFunc([]string{"ListenAndServe", "ListenAndServeTLS", "Serve", "ServeTLS"},
		func(name string) bool { return isHTTP(selector, name) })
}

func isHTTP(selector *ast.SelectorExpr, name string) bool {
	from, ok := selector.X.(*ast.Ident)
	return ok && from.Name == "http" && selector.Sel.Name == name
}

func TestNoProgramServesHTTPWithoutHeaderLimits(t *testing.T) {
	set, files := token.NewFileSet(), 0
	for _, root := range []string{"../../cmd", "../../internal", "../../pkg", "../../../excalibase-vault"} {
		err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
			if err != nil || entry.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") || strings.Contains(path, "testutil") {
				return err
			}
			file, err := parser.ParseFile(set, path, nil, 0)
			if err != nil {
				return err
			}
			files++
			for _, at := range unboundedServers(set, file) {
				t.Errorf("%s: set MaxHeaderBytes and ReadHeaderTimeout on an http.Server", at)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if files < 500 {
		t.Fatalf("read only %d files", files)
	}
}
