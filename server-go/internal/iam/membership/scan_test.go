package membership

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// reader is one place outside this package that reads who belongs to an org.
type reader struct {
	Dir      string // package directory, relative to the server module
	Function string // enclosing function, or the declared name for package level
	Token    string
	Why      string // why it is not behind Of / OrgsOf / Members yet
}

func (r reader) key() string { return r.Dir + " " + r.Function + " " + r.Token }

// readerTokens are the names that read a membership row or a member's role.
var readerTokens = map[string]bool{
	"GetOrgMember": true, "FindOrgsByUser": true, "ListOrgMembers": true,
	"RoleAtLeast": true, "OrgRoleAtLeast": true, "HasOrgPermission": true, "RoleHolds": true,
}

const (
	tokenMemberRole = ".Role on a member"
	tokenTable      = "org_members"
)

// the store behind the interface, the fakes and this package are where the
// reads belong; everything else must go through the package.
var homeDirs = []string{"internal/iam/membership", "internal/testutil"}

var homeFiles = map[string]bool{
	"internal/storage/store.go":                  true,
	"internal/storage/postgres/pg_orgs.go":       true,
	"internal/storage/postgres/pg_orgs_owned.go": true,
}

// stillOutside is every reader left, pinned: a new one fails the test, and so
// does an entry that no longer matches code.
var stillOutside = []reader{
	{"internal/handler", "Get", "RoleAtLeast", "asks the ProjectAccess the gate resolved, which asks membership; no store read"},
	{"internal/handler", "Routes", "ListOrgMembers", "names the route's own handler method, not a store read"},
	{"internal/iam", "managedDocument", "RoleHolds", "builds the managed policy from the role table; reads no row"},
	{"internal/middleware", "May", "RoleAtLeast", "calls the ProjectAccess own RoleAtLeast, which asks membership"},
	{"internal/middleware", "gateProjectRole", "RoleAtLeast", "the route gate asks the resolved ProjectAccess"},
	{"internal/routepolicy", "RoleHolds", "OrgRoleAtLeast", "the role ladder itself, over a role it is handed"},
	{"internal/routepolicy", "expectTenant", "OrgRoleAtLeast", "route-table expectation over a stated role, not a stored one"},
	{"internal/storage/postgres", "Audience", "org_members", "SQL join picking owner and admin mail recipients in bulk; moves with the tables"},
	{"internal/storage/postgres", "CanReceive", "org_members", "SQL join deciding one credit-notice recipient; moves with the tables"},
	{"internal/storage/postgres", "userOrgsSQL", "org_members", "SQL join for the admin console's user detail; moves with the tables"},
	{"internal/storage/postgres", "userProjectsSQL", "org_members", "SQL join for the admin console's user detail; moves with the tables"},
}

func TestOnlyMembershipReadsOrgMembers(t *testing.T) {
	found := scanServer(t)
	pinned := map[string]reader{}
	for _, r := range stillOutside {
		pinned[r.key()] = r
	}
	var fresh, gone []string
	for key := range found {
		if _, ok := pinned[key]; !ok {
			fresh = append(fresh, key)
		}
	}
	for key := range pinned {
		if _, ok := found[key]; !ok {
			gone = append(gone, key)
		}
	}
	sort.Strings(fresh)
	sort.Strings(gone)
	for _, r := range stillOutside {
		t.Logf("still outside: %s (%s)", r.key(), r.Why)
	}
	if len(fresh) > 0 {
		t.Errorf("new membership reader outside the membership package (move it behind membership.Of/OrgsOf/Members, or pin it with a reason):\n  %s", strings.Join(fresh, "\n  "))
	}
	if len(gone) > 0 {
		t.Errorf("allow-list entry no longer exists (delete it):\n  %s", strings.Join(gone, "\n  "))
	}
}

func scanServer(t *testing.T) map[string]bool {
	t.Helper()
	root := filepath.Join("..", "..", "..")
	found := map[string]bool{}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			if d.Name() == "testdata" || d.Name() == "vendor" || skipDir(rel) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") || homeFiles[rel] {
			return nil
		}
		scanFile(t, path, filepath.ToSlash(filepath.Dir(rel)), found)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return found
}

func skipDir(rel string) bool {
	for _, home := range homeDirs {
		if rel == home {
			return true
		}
	}
	return false
}

func scanFile(t *testing.T, path, dir string, found map[string]bool) {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
	if err != nil {
		t.Fatalf("parse %s: %v", path, err)
	}
	for _, decl := range file.Decls {
		name := declName(decl)
		ast.Inspect(decl, func(node ast.Node) bool {
			if tok := readerToken(node, decl); tok != "" {
				found[reader{Dir: dir, Function: name, Token: tok}.key()] = true
			}
			return true
		})
	}
}

func declName(decl ast.Decl) string {
	switch d := decl.(type) {
	case *ast.FuncDecl:
		return d.Name.Name
	case *ast.GenDecl:
		for _, spec := range d.Specs {
			switch s := spec.(type) {
			case *ast.ValueSpec:
				return s.Names[0].Name
			case *ast.TypeSpec:
				return s.Name.Name
			}
		}
	}
	return "-"
}

// readerToken names what node reads, or "". The definition of a name is not a
// read of it, so a function's own name does not count.
func readerToken(node ast.Node, decl ast.Decl) string {
	switch n := node.(type) {
	case *ast.Ident:
		if fn, ok := decl.(*ast.FuncDecl); ok && n == fn.Name {
			return ""
		}
		if readerTokens[n.Name] {
			return n.Name
		}
	case *ast.SelectorExpr:
		if n.Sel.Name == "Role" && strings.Contains(strings.ToLower(exprName(n.X)), "member") {
			return tokenMemberRole
		}
	case *ast.BasicLit:
		if n.Kind == token.STRING {
			if text, err := strconv.Unquote(n.Value); err == nil && strings.Contains(text, tokenTable) {
				return tokenTable
			}
		}
	}
	return ""
}

func exprName(expr ast.Expr) string {
	switch e := expr.(type) {
	case *ast.Ident:
		return e.Name
	case *ast.SelectorExpr:
		return fmt.Sprintf("%s.%s", exprName(e.X), e.Sel.Name)
	case *ast.StarExpr:
		return exprName(e.X)
	case *ast.IndexExpr:
		return exprName(e.X)
	}
	return ""
}
