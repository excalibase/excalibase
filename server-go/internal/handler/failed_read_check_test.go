package handler

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// EXC-1375: a read that failed says nothing about what was asked for, so it must
// not be answered 401, 403 or 404. This check reads the handlers and the
// middleware and finds a branch that does so for any error. writeReadRefusal is
// the way to write it.

// refusesAfterAFailedRead names "file function" for every such branch in file.
func refusesAfterAFailedRead(fileSet *token.FileSet, file *ast.File) []string {
	var found []string
	name := filepath.Base(fileSet.Position(file.Pos()).Filename)
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok {
			continue
		}
		ast.Inspect(fn, func(n ast.Node) bool {
			if branch, ok := n.(*ast.IfStmt); ok && readMayHaveFailed(branch) && answersARefusal(branch.Body) {
				found = append(found, fmt.Sprintf("%s %s", name, fn.Name.Name))
			}
			if branch, ok := n.(*ast.CaseClause); ok && slices.ContainsFunc(branch.List, namesAnyError) && answersARefusal(&ast.BlockStmt{List: branch.Body}) {
				found = append(found, fmt.Sprintf("%s %s", name, fn.Name.Name))
			}
			return true
		})
	}
	return found
}

// readMayHaveFailed: the branch is taken on any error, or the error was thrown away.
func readMayHaveFailed(branch *ast.IfStmt) bool {
	if assign, ok := branch.Init.(*ast.AssignStmt); ok && len(assign.Lhs) == 2 && len(assign.Rhs) == 1 {
		_, call := assign.Rhs[0].(*ast.CallExpr)
		if blank, ok := assign.Lhs[1].(*ast.Ident); ok && call && blank.Name == "_" {
			return true
		}
	}
	return namesAnyError(branch.Cond)
}

// namesAnyError: the condition holds for an error without asking which one.
func namesAnyError(cond ast.Expr) bool {
	switch e := cond.(type) {
	case *ast.ParenExpr:
		return namesAnyError(e.X)
	case *ast.BinaryExpr:
		if e.Op == token.LOR {
			return namesAnyError(e.X) || namesAnyError(e.Y)
		}
		// err != nil && errors.Is(err, x) names its error.
		if e.Op == token.LAND {
			return false
		}
		left, ok := e.X.(*ast.Ident)
		right, isNil := e.Y.(*ast.Ident)
		return ok && isNil && e.Op == token.NEQ && right.Name == "nil" && strings.Contains(strings.ToLower(left.Name), "err")
	}
	return false
}

// answersARefusal: the block itself names 401, 403 or 404. A nested branch is judged on its own.
func answersARefusal(body *ast.BlockStmt) bool {
	found := false
	ast.Inspect(body, func(n ast.Node) bool {
		switch node := n.(type) {
		case *ast.CallExpr:
			// writeReadRefusal takes the status and only answers it for a record that is not there.
			called, ok := node.Fun.(*ast.Ident)
			return !ok || called.Name != "writeReadRefusal"
		case *ast.IfStmt, *ast.SwitchStmt, *ast.TypeSwitchStmt, *ast.FuncLit:
			return false
		case *ast.SelectorExpr:
			switch node.Sel.Name {
			case "StatusUnauthorized", "StatusForbidden", "StatusNotFound":
				found = true
			}
		}
		return true
	})
	return found
}

// refusalsIn counts the places refusesAfterAFailedRead names in the handlers
// and the middleware.
func refusalsIn(t *testing.T, patterns ...string) map[string]int {
	t.Helper()
	var files []string
	for _, pattern := range patterns {
		matched, err := filepath.Glob(pattern)
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, matched...)
	}
	if len(files) < 100 {
		t.Fatalf("only %d files read; the check looks in the wrong place", len(files))
	}
	fileSet := token.NewFileSet()
	found := map[string]int{}
	for _, path := range files {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fileSet, path, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, place := range refusesAfterAFailedRead(fileSet, file) {
			found[place]++
		}
	}
	return found
}

func TestNoFailedReadIsAnsweredAsARefusal(t *testing.T) {
	found := refusalsIn(t, "*.go", "../middleware/*.go")
	for place, count := range found {
		if count > knownRefusals[place].count {
			t.Errorf("%s: a failed read is answered 401, 403 or 404 (%d, %d known); use writeReadRefusal", place, count, knownRefusals[place].count)
		}
	}
	for place, known := range knownRefusals {
		if found[place] < known.count {
			t.Errorf("%s: now %d, the list says %d; lower it", place, found[place], known.count)
		}
	}
}

type knownRefusal struct {
	count int
	why   string
}

var knownRefusals = map[string]knownRefusal{
	"org_invite_cancel.go CancelPendingInvite": {1, "the id in the path is not a number: input, not a read"},
	"storage_tus.go serveTusScoped":            {1, "the upload id in the path does not open: input, not a read"},
}

// The check is only worth what it catches: each wrong way is found, the right way is not.
func TestTheCheckSeesEveryWayToWriteIt(t *testing.T) {
	const status = "http.StatusNotFound"
	cases := map[string]struct {
		body  string
		found int
	}{
		"any error":          {`if err != nil { httpError(w, "x", ` + status + `) }`, 1},
		"error or nothing":   {`if err != nil || x == nil { httpError(w, "x", ` + status + `) }`, 1},
		"thrown away":        {`if x, _ := s.Find(); x == nil { httpError(w, "x", ` + status + `) }`, 1},
		"set in the if":      {`if lookupErr := s.Find(); lookupErr != nil { return ` + status + ` }`, 1},
		"a switch case":      {`switch { case err != nil: httpError(w, "x", http.StatusForbidden) }`, 1},
		"a named error":      {`if errors.Is(err, errGone) { httpError(w, "x", ` + status + `) }`, 0},
		"named and any":      {`if err != nil && errors.Is(err, errGone) { httpError(w, "x", ` + status + `) }`, 0},
		"the shared way":     {`if err != nil || x == nil { writeReadRefusal(w, err, ` + status + `, "x") }`, 0},
		"another status":     {`if err != nil { httpError(w, "x", http.StatusInternalServerError) }`, 0},
		"found nothing only": {`if x == nil { httpError(w, "x", ` + status + `) }`, 0},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			fileSet := token.NewFileSet()
			file, err := parser.ParseFile(fileSet, "x.go", "package x\nfunc f() {\n"+c.body+"\n}", 0)
			if err != nil {
				t.Fatal(err)
			}
			if found := refusesAfterAFailedRead(fileSet, file); len(found) != c.found {
				t.Errorf("found %d, want %d: %s", len(found), c.found, c.body)
			}
		})
	}
}
