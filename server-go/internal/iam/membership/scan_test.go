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

// key names the function by receiver, so Foo.Get and Bar.Get are pinned apart.
func (r reader) key() string { return r.Dir + " " + r.Function + " " + r.Token }

// readerTokens are the names that read a membership row or a member's role.
var readerTokens = map[string]bool{
	"GetOrgMember": true, "FindOrgsByUser": true, "ListOrgMembers": true,
	"RoleAtLeast": true, "OrgRoleAtLeast": true, "HasOrgPermission": true, "RoleHolds": true,
}

const whyMirror = "SQL that backs the IAM mirror of the roles; moves with the tables"

const whyStore = "the store behind the interface: reads and writes the table rows"

const (
	tokenMemberRole = ".Role on a member"
	tokenTable      = "org_members"
)

// this package and the fakes are where the reads belong; the store's own
// functions are pinned below, not skipped, so a new reader beside them fails.
var homeDirs = []string{"internal/iam/membership", "internal/testutil"}

// stillOutside is every reader left, pinned: a new one fails the test, and so
// does an entry that no longer matches code.
var stillOutside = []reader{
	{"internal/accountdelete", "lockOrgOwnerSQL", tokenTable, "the ownership transfer checks the new owner's member row under the org's row lock, in its own transaction; moves with the tables"},
	{"internal/accountdelete", "saveConfirmSQL", tokenTable, "the account deletion's mail list of a team's other owners, read in the request's transaction; moves with the tables"},
	{"internal/accountdelete", "userStateSQL", tokenTable, "counts an owned org's other members under the deletion's locks to tell a solo org from a shared one; moves with the tables"},
	{"internal/handler", "rightsOf", "RoleAtLeast", "asks the ProjectAccess the gate resolved, which asks membership; no store read"},
	{"internal/handler", "OrgHandler.Routes", "ListOrgMembers", "names the route's own handler method, not a store read"},
	{"internal/iam", "managedDocument", "RoleHolds", "builds the managed policy from the role table; reads no row"},
	{"internal/middleware", "ProjectAccess.May", "RoleAtLeast", "calls the ProjectAccess own RoleAtLeast, which asks membership"},
	{"internal/middleware", "holdsRung", "RoleAtLeast", "the route gate asks the resolved ProjectAccess; while the policies decide it passes what the enforcing gate allowed"},
	{"internal/routepolicy", "RoleHolds", "OrgRoleAtLeast", "the role ladder itself, over a role it is handed"},
	{"internal/routepolicy", "expectTenant", "OrgRoleAtLeast", "route-table expectation over a stated role, not a stored one"},
	{"internal/storage/postgres", "Store.AcceptPendingInvite", "org_members", whyStore},
	{"internal/storage/postgres", "Store.AddOrgMember", "org_members", whyStore},
	{"internal/storage/postgres", "Store.FindOrgsByUser", "org_members", whyStore},
	{"internal/storage/postgres", "Store.GetOrgMember", "org_members", whyStore},
	{"internal/storage/postgres", "Store.ListOrgMembers", "org_members", whyStore},
	{"internal/storage/postgres", "Store.RemoveOrgMember", "org_members", whyStore},
	{"internal/storage/postgres", "Store.UpdateOrgMemberRole", "org_members", whyStore},
	{"internal/storage/postgres", "lockOwnersAndMember", "org_members", "locks the owners and the member row, the first step of every membership write"},
	{"internal/storage/postgres", "updateRoleSQL", "org_members", "the store's row move: writes the member row when a person gains or loses their role as a row"},
	{"internal/storage/postgres", "rowlessPrincipalsSQL", "org_members", "finds people with attachments and no member row, whom no membership read can show"},
	{"internal/storage/postgres", "insertOwnedOrg", "org_members", whyStore},
	{"internal/storage", "OrgStore", "FindOrgsByUser", "the store interface declares the read; it answers nothing"},
	{"internal/storage", "OrgStore", "GetOrgMember", "the store interface declares the read; it answers nothing"},
	{"internal/storage", "OrgStore", "ListOrgMembers", "the store interface declares the read; it answers nothing"},
	{"internal/storage/postgres", "CreditNoticeStore.audienceRows", "org_members", "SQL join picking owner and admin mail recipients in bulk; moves with the tables"},
	{"internal/storage/postgres", "CreditNoticeStore.CanReceive", "org_members", "SQL join deciding one credit-notice recipient; moves with the tables"},
	{"internal/storage/postgres", "makerRoleSQL", "org_members", "reads the role of a key's maker after a change, inside the change's transaction"},
	{"internal/storage/postgres", "missingMirrorSQL", "org_members", whyMirror},
	{"internal/storage/postgres", "remainingMirrorSQL", "org_members", whyMirror},
	{"internal/storage/postgres", "staleMirrorSQL", "org_members", whyMirror},
	{"internal/storage/postgres", "userOrgsSQL", "org_members", "SQL join for the admin console's user detail; moves with the tables"},
	{"internal/storage/postgres", "userProjectsSQL", "org_members", "SQL join for the admin console's user detail; moves with the tables"},
	{"internal/storage/postgres", "grantOrgMember", "org_members", "the member_grants kind label for an org membership (EXC-988); names the table, reads no row"},
	{"internal/storage/postgres", "userCredentialKinds", "org_members", "the undo of a change of address lists the tables it takes, in lock order (EXC-988); the removal itself goes through the grants it recorded"},
	{"internal/sshtunnel", "PostgresFacts.MemberRole", tokenMemberRole, "reads the key user's grants through membership.Of and hands the role to the SSH authorizer's action check; goes when the authorizer asks the policies"},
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
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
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
		if d.Recv != nil && len(d.Recv.List) > 0 {
			return exprName(d.Recv.List[0].Type) + "." + d.Name.Name
		}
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
	case *ast.BasicLit, *ast.BinaryExpr:
		// Limit: SQL joined from named constants or variables is not seen.
		if text, ok := literalText(n.(ast.Expr)); ok && strings.Contains(text, tokenTable) {
			return tokenTable
		}
	}
	return ""
}

// literalText is the string a literal, or literals joined with +, spells.
func literalText(expr ast.Expr) (string, bool) {
	switch e := expr.(type) {
	case *ast.BasicLit:
		if e.Kind != token.STRING {
			return "", false
		}
		text, err := strconv.Unquote(e.Value)
		return text, err == nil
	case *ast.BinaryExpr:
		left, okLeft := literalText(e.X)
		right, okRight := literalText(e.Y)
		return left + right, e.Op == token.ADD && okLeft && okRight
	case *ast.ParenExpr:
		return literalText(e.X)
	}
	return "", false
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
