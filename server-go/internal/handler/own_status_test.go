package handler

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// answersInside are the files whose answers only a program inside the platform reads, without the proxy in front: each
// reads 502 as "it failed" and 503 as something else or as nothing.
var answersInside = []string{"internal_email.go", "project_wake.go", "waker.go"}

// The proxy in front of the platform replaces the body of a 502 and a 504 with a page of its own, so the caller never
// reads why (EXC-1553). Our own answers use outsideFailed, statusMayBeDone or 422; what a customer's own function or
// app answered is passed on as it is.
func TestNoAnswerOfOursUsesAStatusWhoseBodyIsReplaced(t *testing.T) {
	var inside []string
	for _, pattern := range []string{"*.go", "../middleware/*.go", "../../cmd/server/*.go"} {
		for _, path := range productFiles(t, pattern) {
			file, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
			if err != nil {
				t.Fatal(err)
			}
			switch replaced := replacedStatuses(file); {
			case len(replaced) == 0:
			case slices.Contains(answersInside, path):
				inside = append(inside, path)
			default:
				t.Errorf("%s answers %v: the caller would not read the answer", path, replaced)
			}
		}
	}
	if !slices.Equal(inside, answersInside) {
		t.Errorf("only %v still need the exception, not %v", inside, answersInside)
	}
}

func productFiles(t *testing.T, pattern string) []string {
	t.Helper()
	files, err := filepath.Glob(pattern)
	if err != nil || len(files) == 0 {
		t.Fatalf("%s: %d files, %v", pattern, len(files), err)
	}
	return slices.DeleteFunc(files, func(path string) bool { return strings.HasSuffix(path, "_test.go") })
}

func replacedStatuses(file *ast.File) (found []string) {
	ast.Inspect(file, func(n ast.Node) bool {
		switch v := n.(type) {
		case *ast.SelectorExpr:
			if v.Sel.Name == "StatusBadGateway" || v.Sel.Name == "StatusGatewayTimeout" {
				found = append(found, v.Sel.Name)
			}
		case *ast.BasicLit:
			if v.Value == "502" || v.Value == "504" {
				found = append(found, v.Value)
			}
		}
		return true
	})
	return found
}

func TestTheScanForReplacedStatusesFindsEachWayToWriteOne(t *testing.T) {
	file, err := parser.ParseFile(token.NewFileSet(), "x.go", `package x
func a(w W) { w.WriteHeader(http.StatusBadGateway); w.WriteHeader(http.StatusGatewayTimeout); w.WriteHeader(502); w.WriteHeader(504); w.WriteHeader(503) }`, 0)
	if err != nil {
		t.Fatal(err)
	}
	if found := replacedStatuses(file); len(found) != 4 {
		t.Fatalf("found %v, want four", found)
	}
}
