package containerexec

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strings"
	"testing"
)

// A container Exec that is neither Multiplexed nor run through Run can report
// exit 0 before the command has finished (EXC-495), so a failure passes.
func TestNoContainerExecTrustsAnExitCodeWithoutDrainingOutput(t *testing.T) {
	root := filepath.Join("..", "..")
	var undrained []string
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil || entry.IsDir() || !strings.HasSuffix(path, ".go") || filepath.Base(filepath.Dir(path)) == "containerexec" {
			return walkErr
		}
		found, err := undrainedExecs(path)
		undrained = append(undrained, found...)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, position := range undrained {
		t.Errorf("%s: container Exec without tcexec.Multiplexed(); use containerexec.Run or Must", position)
	}
}

func undrainedExecs(path string) ([]string, error) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, path, nil, 0)
	if err != nil {
		return nil, err
	}
	var found []string
	ast.Inspect(file, func(node ast.Node) bool {
		call, ok := node.(*ast.CallExpr)
		if ok && isContainerExec(call) && !drainsOutput(call) {
			found = append(found, fset.Position(call.Pos()).String())
		}
		return true
	})
	return found, nil
}

// isContainerExec matches X.Exec(ctx, ...): database/sql's Exec takes a query
// first, and its context form is ExecContext.
func isContainerExec(call *ast.CallExpr) bool {
	selector, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || selector.Sel.Name != "Exec" || len(call.Args) < 2 {
		return false
	}
	switch first := call.Args[0].(type) {
	case *ast.Ident:
		return first.Name == "ctx"
	case *ast.CallExpr:
		return isContextConstructor(first)
	}
	return false
}

func isContextConstructor(call *ast.CallExpr) bool {
	selector, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	return selector.Sel.Name == "Context" || selector.Sel.Name == "Background" || selector.Sel.Name == "TODO"
}

// drainsOutput accepts a call that names Multiplexed, or that forwards an
// options slice built by a caller that does (options...).
func drainsOutput(call *ast.CallExpr) bool {
	if call.Ellipsis.IsValid() {
		return true
	}
	for _, arg := range call.Args[2:] {
		if inner, ok := arg.(*ast.CallExpr); ok {
			if selector, ok := inner.Fun.(*ast.SelectorExpr); ok && selector.Sel.Name == "Multiplexed" {
				return true
			}
		}
	}
	return false
}
