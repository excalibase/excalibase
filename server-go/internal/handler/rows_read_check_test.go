package handler

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/parser"
	"go/printer"
	"go/token"
	"strings"
	"testing"
)

// EXC-1422: a row loop ends the same way at the last row and at a broken
// connection. Only Err() tells them apart, so a list read without asking it can
// be a short list taken as whole.

// loopsWithoutErr names "file function" for every row loop that never asks.
func loopsWithoutErr(rel string, fileSet *token.FileSet, file *ast.File) []string {
	text := func(n ast.Node) string {
		var out bytes.Buffer
		_ = printer.Fprint(&out, fileSet, n)
		return out.String()
	}
	var found []string
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Body == nil {
			continue
		}
		body := text(fn.Body)
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			loop, ok := n.(*ast.ForStmt)
			if !ok || loop.Cond == nil {
				return true
			}
			rows, isNext := strings.CutSuffix(text(loop.Cond), ".Next()")
			if isNext && !strings.Contains(body, rows+".Err()") {
				found = append(found, fmt.Sprintf("%s %s", rel, fn.Name.Name))
			}
			return true
		})
	}
	return found
}

func TestEveryRowLoopAsksWhetherTheReadBrokeOff(t *testing.T) {
	eachGoFile(t, func(rel string, fileSet *token.FileSet, file *ast.File) {
		for _, place := range loopsWithoutErr(rel, fileSet, file) {
			t.Errorf("%s: a row loop never asks Err(); a broken read is taken as the whole list", place)
		}
	})
}

func TestTheRowLoopCheckSeesAMissingErr(t *testing.T) {
	cases := map[string]struct {
		body  string
		found int
	}{
		"never asked": {"for rows.Next() { }\n return nil", 1},
		"asked":       {"for rows.Next() { }\n return rows.Err()", 0},
		"another's":   {"for more.Next() { }\n return rows.Err()", 1},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			fileSet := token.NewFileSet()
			file, err := parser.ParseFile(fileSet, "x.go", "package x\nfunc f() error {\n"+c.body+"\n}", 0)
			if err != nil {
				t.Fatal(err)
			}
			if found := loopsWithoutErr("x.go", fileSet, file); len(found) != c.found {
				t.Errorf("found %d, want %d", len(found), c.found)
			}
		})
	}
}
