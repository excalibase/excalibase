package main

import (
	"fmt"
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"sort"
	"strings"

	"golang.org/x/tools/go/packages"
)

// roleNames are the org roles, as a string literal in code.
var roleNameSet = map[string]bool{"owner": true, "admin": true, "developer": true, "viewer": true}

// roleHelpers answer "which role" instead of "which action".
var roleHelpers = map[string]bool{
	"RoleAtLeast": true, "roleHolds": true, "RoleHolds": true,
	"HasOrgPermission": true, "orgRoleRank": true,
}

// roleHolders are the types whose Role field is an org role, by package name.
var roleHolders = map[string][]string{
	"domain":     {"OrgMember", "Org"},
	"membership": {"Grants"},
}

// roleUse is one way a function reads or compares an org role. Its key is the
// package and the function, so a check cannot be weakened in place unseen.
type roleUse struct{ pkg, function, what string }

func (use roleUse) key() string { return use.pkg + ":" + use.function }

// roleScan is what one scan knows: the type information, and where the Role
// fields of the org types are declared. A selector is compared on that field,
// so an alias, a defined type or an embedding of the type is read the same.
type roleScan struct {
	fset       *token.FileSet
	roleFields map[string]string
}

// scanRoleUses lists every org-role read in the packages matching the
// patterns under dir: a Role field of an org member, an OrgRole identifier, a
// role helper referenced at all, or a role name compared as a constant.
func scanRoleUses(dir string, patterns ...string) ([]roleUse, error) {
	scan := &roleScan{fset: token.NewFileSet(), roleFields: map[string]string{}}
	config := &packages.Config{
		Dir: dir, Fset: scan.fset,
		Mode: packages.NeedName | packages.NeedFiles | packages.NeedSyntax |
			packages.NeedTypes | packages.NeedTypesInfo | packages.NeedImports | packages.NeedModule,
	}
	loaded, err := packages.Load(config, patterns...)
	if err != nil {
		return nil, err
	}
	for _, pkg := range loaded {
		if len(pkg.Errors) > 0 {
			return nil, pkg.Errors[0]
		}
		scan.recordRoleFields(pkg)
	}
	var uses []roleUse
	for _, pkg := range loaded {
		for _, file := range pkg.Syntax {
			uses = append(uses, scan.fileRoleUses(pkg, file)...)
		}
	}
	return uses, nil
}

func (scan *roleScan) recordRoleFields(pkg *packages.Package) {
	if pkg.Types == nil {
		return
	}
	for _, holder := range roleHolders[pkg.Name] {
		object := pkg.Types.Scope().Lookup(holder)
		if object == nil {
			continue
		}
		fields, ok := object.Type().Underlying().(*types.Struct)
		for i := 0; ok && i < fields.NumFields(); i++ {
			if fields.Field(i).Name() == "Role" {
				scan.roleFields[scan.where(fields.Field(i).Pos())] = holder
			}
		}
	}
}

func (scan *roleScan) where(pos token.Pos) string {
	position := scan.fset.Position(pos)
	return fmt.Sprintf("%s:%d", position.Filename, position.Line)
}

func (scan *roleScan) fileRoleUses(pkg *packages.Package, file *ast.File) []roleUse {
	name := strings.TrimPrefix(strings.TrimPrefix(pkg.PkgPath, pkg.Module.Path), "/")
	var uses []roleUse
	for _, decl := range file.Decls {
		for _, unit := range declUnits(decl) {
			ast.Inspect(unit.node, func(node ast.Node) bool {
				for _, what := range scan.roleUsesAt(pkg.TypesInfo, node) {
					uses = append(uses, roleUse{name, unit.name, what})
				}
				return true
			})
		}
	}
	return uses
}

// declUnit is a function, or one var, const or type, that a read belongs to.
type declUnit struct {
	name string
	node ast.Node
}

func declUnits(decl ast.Decl) []declUnit {
	switch d := decl.(type) {
	case *ast.FuncDecl:
		return []declUnit{{funcName(d), d}}
	case *ast.GenDecl:
		units := make([]declUnit, 0, len(d.Specs))
		for _, spec := range d.Specs {
			units = append(units, declUnit{specName(d.Tok, spec), spec})
		}
		return units
	}
	return nil
}

func specName(kind token.Token, spec ast.Spec) string {
	switch s := spec.(type) {
	case *ast.ValueSpec:
		return kind.String() + " " + s.Names[0].Name
	case *ast.TypeSpec:
		return "type " + s.Name.Name
	}
	return kind.String()
}

// funcName is "Type.Method" for a method, the plain name for a function.
func funcName(fn *ast.FuncDecl) string {
	if fn.Recv == nil || len(fn.Recv.List) == 0 {
		return fn.Name.Name
	}
	receiver := fn.Recv.List[0].Type
	if star, ok := receiver.(*ast.StarExpr); ok {
		receiver = star.X
	}
	switch generic := receiver.(type) {
	case *ast.IndexExpr:
		receiver = generic.X
	case *ast.IndexListExpr:
		receiver = generic.X
	}
	if ident, ok := receiver.(*ast.Ident); ok {
		return ident.Name + "." + fn.Name.Name
	}
	return fn.Name.Name
}

func (scan *roleScan) roleUsesAt(info *types.Info, node ast.Node) []string {
	switch n := node.(type) {
	case *ast.SelectorExpr:
		return append(scan.selectorUse(info, n), nameUse(n.Sel.Name)...)
	case *ast.Ident:
		return nameUse(n.Name)
	case *ast.BinaryExpr:
		if n.Op == token.EQL || n.Op == token.NEQ {
			return roleNamesAgainst(info, n.X, n.Y)
		}
	case *ast.SwitchStmt:
		return switchRoleNames(info, n)
	case *ast.CallExpr:
		if selector, ok := n.Fun.(*ast.SelectorExpr); ok && selector.Sel.Name == "EqualFold" {
			return roleNamesAgainst(info, n.Args...)
		}
	case *ast.CompositeLit:
		return append(mapKeyRoleNames(info, n), grantsLiteral(info, n)...)
	}
	return nil
}

// selectorUse flags a Role field read on an org member or an org, however the
// type is named, and on any type whose Role is typed as an org role.
func (scan *roleScan) selectorUse(info *types.Info, sel *ast.SelectorExpr) []string {
	selection := info.Selections[sel]
	if sel.Sel.Name != "Role" || selection == nil || selection.Kind() != types.FieldVal {
		return nil
	}
	if holder, ok := scan.roleFields[scan.where(selection.Obj().Pos())]; ok {
		return []string{"." + holder + ".Role read"}
	}
	if named, ok := types.Unalias(selection.Type()).(*types.Named); ok && named.Obj().Name() == "OrgRole" {
		return []string{".Role of type OrgRole read"}
	}
	return nil
}

func switchRoleNames(info *types.Info, stmt *ast.SwitchStmt) []string {
	if stmt.Tag == nil || !namedLikeARole(stmt.Tag) {
		return nil
	}
	var found []string
	for _, clause := range stmt.Body.List {
		found = append(found, roleNames(info, clause.(*ast.CaseClause).List...)...)
	}
	return found
}

func nameUse(name string) []string {
	if strings.HasPrefix(name, "OrgRole") || roleHelpers[name] {
		return []string{name + " referenced"}
	}
	return nil
}

// roleNames lists the role names among the expressions, by constant value: a
// literal, a named constant, a parenthesised or joined one.
func roleNames(info *types.Info, exprs ...ast.Expr) []string {
	var found []string
	for _, expr := range exprs {
		if value := info.Types[expr].Value; value != nil && value.Kind() == constant.String {
			if text := constant.StringVal(value); roleNameSet[text] {
				found = append(found, fmt.Sprintf("literal %q compared", text))
			}
		}
	}
	return found
}

// roleNamesAgainst reports role names compared with something that is named
// like a role; "admin" against a user or a database login is not a role check.
func roleNamesAgainst(info *types.Info, exprs ...ast.Expr) []string {
	for _, expr := range exprs {
		if namedLikeARole(expr) {
			return roleNames(info, exprs...)
		}
	}
	return nil
}

func namedLikeARole(expr ast.Expr) bool {
	found := false
	ast.Inspect(expr, func(node ast.Node) bool {
		if ident, ok := node.(*ast.Ident); ok && strings.Contains(strings.ToLower(ident.Name), "role") {
			found = true
		}
		return !found
	})
	return found
}

// mapKeyRoleNames flags a map literal keyed by two or more role names: a role table.
func mapKeyRoleNames(info *types.Info, lit *ast.CompositeLit) []string {
	if _, ok := info.Types[lit].Type.Underlying().(*types.Map); !ok {
		return nil
	}
	var keys []ast.Expr
	for _, element := range lit.Elts {
		if pair, ok := element.(*ast.KeyValueExpr); ok {
			keys = append(keys, pair.Key)
		}
	}
	if found := roleNames(info, keys...); len(found) > 1 {
		return found
	}
	return nil
}

// grantsLiteral flags grants written out by hand: they answer for a role no
// membership row holds.
func grantsLiteral(info *types.Info, lit *ast.CompositeLit) []string {
	named, ok := types.Unalias(info.Types[lit].Type).(*types.Named)
	if !ok || len(lit.Elts) == 0 || named.Obj().Name() != "Grants" || named.Obj().Pkg().Name() != "membership" {
		return nil
	}
	return []string{"Grants built from a role"}
}

// roleReadProblems compares what the scan found with what is allowed: a read
// nobody allowed, and an allowance that reads nothing now.
func roleReadProblems(uses []roleUse, allowed map[string]string) []string {
	found := map[string][]string{}
	for _, use := range uses {
		found[use.key()] = append(found[use.key()], use.what)
	}
	var problems []string
	for _, key := range sortedKeys(found) {
		if _, ok := allowed[key]; !ok {
			problems = append(problems, fmt.Sprintf("%s reads an org role (%v): ask for a named action instead", key, found[key]))
		}
	}
	for _, key := range sortedKeys(allowed) {
		if _, ok := found[key]; !ok {
			problems = append(problems, key+" no longer reads a role; drop its allowance")
		}
	}
	return problems
}

func sortedKeys[V any](m map[string]V) []string {
	list := make([]string, 0, len(m))
	for key := range m {
		list = append(list, key)
	}
	sort.Strings(list)
	return list
}

// keys lists each package and function once, in a stable order.
func keys(uses []roleUse) []string {
	seen := map[string][]string{}
	for _, use := range uses {
		seen[use.key()] = nil
	}
	return sortedKeys(seen)
}
