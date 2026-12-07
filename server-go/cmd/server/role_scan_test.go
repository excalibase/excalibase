package main

import (
	"go/ast"
	"go/token"
	"go/types"
	"sort"
	"strconv"
	"strings"

	"golang.org/x/tools/go/packages"
)

// roleNames are the org roles, as a string literal in code.
var roleNames = map[string]bool{"owner": true, "admin": true, "developer": true, "viewer": true}

// roleHelpers answer "which role" instead of "which action".
var roleHelpers = map[string]bool{
	"RoleAtLeast": true, "roleHolds": true, "RoleHolds": true,
	"HasOrgPermission": true, "orgRoleRank": true,
}

// roleHolders are the domain types whose Role field is an org role.
var roleHolders = map[string]bool{"OrgMember": true, "Org": true}

// packageLevel names code outside any function: a var, const or type.
const packageLevel = "(package)"

// roleUse is one way a function reads or compares an org role. Its key is the
// package and the function, so a check cannot be weakened in place unseen.
type roleUse struct{ pkg, function, what string }

func (use roleUse) key() string { return use.pkg + ":" + use.function }

// scanRoleUses lists every org-role read in the packages matching the
// patterns under dir: a Role field of an org member, an OrgRole identifier, a
// role helper referenced at all, or a role name compared as a literal.
func scanRoleUses(dir string, patterns ...string) ([]roleUse, error) {
	config := &packages.Config{
		Dir: dir,
		Mode: packages.NeedName | packages.NeedFiles | packages.NeedSyntax |
			packages.NeedTypes | packages.NeedTypesInfo | packages.NeedImports | packages.NeedModule,
	}
	loaded, err := packages.Load(config, patterns...)
	if err != nil {
		return nil, err
	}
	var uses []roleUse
	for _, pkg := range loaded {
		for _, problem := range pkg.Errors {
			return nil, problem
		}
		for _, file := range pkg.Syntax {
			uses = append(uses, fileRoleUses(pkg, file)...)
		}
	}
	return uses, nil
}

func fileRoleUses(pkg *packages.Package, file *ast.File) []roleUse {
	name := strings.TrimPrefix(strings.TrimPrefix(pkg.PkgPath, pkg.Module.Path), "/")
	var uses []roleUse
	for _, decl := range file.Decls {
		function := packageLevel
		if fn, ok := decl.(*ast.FuncDecl); ok {
			function = funcName(fn)
		}
		ast.Inspect(decl, func(node ast.Node) bool {
			for _, what := range roleUsesAt(pkg.TypesInfo, node) {
				uses = append(uses, roleUse{name, function, what})
			}
			return true
		})
	}
	return uses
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
	if index, ok := receiver.(*ast.IndexExpr); ok {
		receiver = index.X
	}
	if ident, ok := receiver.(*ast.Ident); ok {
		return ident.Name + "." + fn.Name.Name
	}
	return fn.Name.Name
}

func roleUsesAt(info *types.Info, node ast.Node) []string {
	switch n := node.(type) {
	case *ast.SelectorExpr:
		return append(selectorUse(info, n), nameUse(n.Sel.Name)...)
	case *ast.Ident:
		return nameUse(n.Name)
	case *ast.BinaryExpr:
		if n.Op == token.EQL || n.Op == token.NEQ {
			return roleLiterals([]ast.Expr{n.X, n.Y})
		}
	case *ast.CaseClause:
		return roleLiterals(n.List)
	}
	return nil
}

// selectorUse flags a Role field read on an org member, an org, or any type
// whose Role is typed as an org role.
func selectorUse(info *types.Info, sel *ast.SelectorExpr) []string {
	selection := info.Selections[sel]
	if sel.Sel.Name != "Role" || selection == nil || selection.Kind() != types.FieldVal {
		return nil
	}
	if named, ok := deref(selection.Recv()).(*types.Named); ok && holdsOrgRole(named) {
		return []string{"." + named.Obj().Name() + ".Role read"}
	}
	if named, ok := selection.Type().(*types.Named); ok && named.Obj().Name() == "OrgRole" {
		return []string{".Role of type OrgRole read"}
	}
	return nil
}

func holdsOrgRole(named *types.Named) bool {
	obj := named.Obj()
	return obj.Pkg() != nil && obj.Pkg().Name() == "domain" && roleHolders[obj.Name()]
}

func deref(t types.Type) types.Type {
	if pointer, ok := t.(*types.Pointer); ok {
		return pointer.Elem()
	}
	return t
}

func nameUse(name string) []string {
	if strings.HasPrefix(name, "OrgRole") || roleHelpers[name] {
		return []string{name + " referenced"}
	}
	return nil
}

func roleLiterals(exprs []ast.Expr) []string {
	var found []string
	for _, expr := range exprs {
		literal, ok := expr.(*ast.BasicLit)
		if !ok || literal.Kind != token.STRING {
			continue
		}
		if value, err := strconv.Unquote(literal.Value); err == nil && roleNames[value] {
			found = append(found, "literal "+literal.Value+" compared")
		}
	}
	return found
}

// keys lists each package and function once, in a stable order.
func keys(uses []roleUse) []string {
	seen := map[string]bool{}
	var list []string
	for _, use := range uses {
		if !seen[use.key()] {
			seen[use.key()] = true
			list = append(list, use.key())
		}
	}
	sort.Strings(list)
	return list
}
