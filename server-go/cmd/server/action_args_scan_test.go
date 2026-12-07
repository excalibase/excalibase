package main

import (
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"path/filepath"
	"sort"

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
		for _, expr := range actionExprs(pkg.TypesInfo, file) {
			if what := untypedAction(pkg.TypesInfo, expr); what != "" {
				problems = append(problems, fmt.Sprintf("%s: %s is passed as an authz.Action", relPosition(fset, root, expr.Pos()), what))
			}
		}
	}
	return problems
}

func relPosition(fset *token.FileSet, root string, at token.Pos) string {
	pos := fset.Position(at)
	rel, err := filepath.Rel(root, pos.Filename)
	if err != nil {
		rel = pos.Filename
	}
	return fmt.Sprintf("%s:%d", filepath.ToSlash(rel), pos.Line)
}

// actionExprs is every call argument and composite-literal value whose type is authz.Action.
func actionExprs(info *types.Info, file *ast.File) []ast.Expr {
	var exprs []ast.Expr
	ast.Inspect(file, func(node ast.Node) bool {
		switch x := node.(type) {
		case *ast.CallExpr:
			exprs = append(exprs, actionArgs(info, x)...)
		case *ast.KeyValueExpr:
			if isAuthzAction(info.TypeOf(x.Value)) {
				exprs = append(exprs, x.Value)
			}
		}
		return true
	})
	return exprs
}

func actionArgs(info *types.Info, call *ast.CallExpr) []ast.Expr {
	sig, ok := info.TypeOf(call.Fun).(*types.Signature)
	if !ok {
		return nil
	}
	var exprs []ast.Expr
	params := sig.Params()
	for i, arg := range call.Args {
		var param types.Type
		switch {
		case sig.Variadic() && i >= params.Len()-1:
			if slice, isSlice := params.At(params.Len() - 1).Type().(*types.Slice); isSlice {
				param = slice.Elem()
			}
		case i < params.Len():
			param = params.At(i).Type()
		}
		if isAuthzAction(param) {
			exprs = append(exprs, arg)
		}
	}
	return exprs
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
