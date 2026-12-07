package main

import (
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"path/filepath"
	"sort"
	"strings"

	"golang.org/x/tools/go/packages"
)

// untypedActionArguments lists every argument and struct field of type authz.Action, in the
// packages matching the patterns under dir, that is a string literal or a constant not declared
// as an authz.Action.
func untypedActionArguments(dir string, patterns ...string) ([]string, error) {
	fset := token.NewFileSet()
	config := &packages.Config{
		Dir: dir, Fset: fset, Tests: true,
		Mode: packages.NeedName | packages.NeedFiles | packages.NeedSyntax |
			packages.NeedTypes | packages.NeedTypesInfo | packages.NeedImports | packages.NeedModule,
	}
	loaded, err := packages.Load(config, patterns...)
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	for _, pkg := range loaded {
		if len(pkg.Errors) > 0 {
			return nil, pkg.Errors[0]
		}
		for _, problem := range packageActionProblems(fset, dir, pkg) {
			seen[problem] = true
		}
	}
	problems := make([]string, 0, len(seen))
	for problem := range seen {
		problems = append(problems, problem)
	}
	sort.Strings(problems)
	return problems, nil
}

func packageActionProblems(fset *token.FileSet, dir string, pkg *packages.Package) []string {
	root := dir
	if pkg.Module != nil {
		root = pkg.Module.Dir
	}
	var problems []string
	for _, file := range pkg.Syntax {
		inTest := strings.HasSuffix(fset.Position(file.Pos()).Filename, "_test.go")
		for _, expr := range actionExprs(pkg.TypesInfo, file) {
			if literalAllowed(expr, inTest) {
				continue
			}
			if what := untypedAction(pkg.TypesInfo, expr); what != "" {
				problems = append(problems, fmt.Sprintf("%s: %s is passed as an authz.Action", relPosition(fset, root, expr.Pos()), what))
			}
		}
	}
	return problems
}

// literalAllowed: "" is "no action" anywhere, and a test may spell an action that does not exist
// to prove it is refused. A role const is never allowed.
func literalAllowed(expr ast.Expr, inTest bool) bool {
	lit, ok := expr.(*ast.BasicLit)
	return ok && (lit.Value == `""` || inTest)
}

func relPosition(fset *token.FileSet, root string, at token.Pos) string {
	pos := fset.Position(at)
	rel, err := filepath.Rel(root, pos.Filename)
	if err != nil {
		rel = pos.Filename
	}
	return fmt.Sprintf("%s:%d", filepath.ToSlash(rel), pos.Line)
}

// actionExprs is every constant expression the type checker gave the type authz.Action, outside
// the declarations of authz.Action constants themselves.
func actionExprs(info *types.Info, file *ast.File) []ast.Expr {
	declared := actionConstValues(info, file)
	var exprs []ast.Expr
	ast.Inspect(file, func(node ast.Node) bool {
		expr, ok := node.(ast.Expr)
		if !ok || declared[expr] {
			return true
		}
		if tv, recorded := info.Types[expr]; recorded && tv.Value != nil && isAuthzAction(tv.Type) {
			exprs = append(exprs, ast.Unparen(expr))
			return false
		}
		return true
	})
	return exprs
}

// actionConstValues is the value of each `const X authz.Action = …`: the place a name is given.
func actionConstValues(info *types.Info, file *ast.File) map[ast.Expr]bool {
	declared := map[ast.Expr]bool{}
	ast.Inspect(file, func(node ast.Node) bool {
		spec, ok := node.(*ast.ValueSpec)
		if !ok {
			return true
		}
		for i, name := range spec.Names {
			if c, isConst := info.Defs[name].(*types.Const); isConst && isAuthzAction(c.Type()) && i < len(spec.Values) {
				declared[spec.Values[i]] = true
			}
		}
		return true
	})
	return declared
}

func untypedAction(info *types.Info, expr ast.Expr) string {
	switch x := expr.(type) {
	case *ast.BasicLit:
		return "string literal " + x.Value
	case *ast.Ident:
		if c, ok := info.Uses[x].(*types.Const); ok && !isAuthzAction(c.Type()) {
			return fmt.Sprintf("const %s (%s)", c.Name(), c.Type())
		}
	case *ast.SelectorExpr:
		if c, ok := info.Uses[x.Sel].(*types.Const); ok && !isAuthzAction(c.Type()) {
			return fmt.Sprintf("const %s.%s (%s)", c.Pkg().Name(), c.Name(), c.Type())
		}
	}
	return ""
}

func isAuthzAction(t types.Type) bool {
	named, ok := types.Unalias(t).(*types.Named)
	if !ok || named.Obj().Pkg() == nil {
		return false
	}
	return named.Obj().Name() == "Action" && named.Obj().Pkg().Name() == "authz"
}
