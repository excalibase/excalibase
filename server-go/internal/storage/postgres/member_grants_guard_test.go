package postgres

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
)

// grantWritePattern is SQL that gives someone a membership, a role or an attachment, or changes what a
// policy allows or whether a service account's keys work.
var grantWritePattern = regexp.MustCompile(`(?is)\b(INSERT\s+INTO|UPDATE)\s+(org_members|project_members|iam_attachments|iam_policies|service_accounts)\b`)

// grantWriters names every declaration whose SQL writes a membership, a role, an attachment, a policy or a
// service account's state, and how the write is recorded, so an undo of a change of address removes or
// lists it (EXC-988). A new one fails TestEveryGrantWriteIsRecorded until it records and is named here.
var grantWriters = map[string]string{
	"insertRowSQL":             "writeAccess runs inside changePrincipal, which records the person's access before it",
	"updateRoleSQL":            "writeAccess runs inside changePrincipal, which records the person's access before it",
	"insertGrantSQL":           "writeAccess runs inside changePrincipal, which records the person's access before it",
	"AddOrgMember":             "records an org_member grant by AddedBy",
	"UpdateOrgMemberRole":      "records the member's access before the change by the actor",
	"AcceptPendingInvite":      "records an org_member grant by the inviter, at the time of the invite",
	"AddProjectMember":         "records a project_member grant by AddedBy",
	"setProjectRoleSQL":        "UpdateProjectMemberRole records the project role before the change by the actor",
	"insertOwnedOrg":           "not a grant: the account joins the org it creates and nobody else gains anything",
	"missingMirrorSQL":         "not a grant: a mirror row restates a member row, whose writes are recorded",
	"refileMembersToSibling":   "not a grant: project members move to a sibling database of their container and keep their roles",
	"insertPolicySQL":          "not a grant: a new policy gives nothing until it is attached, and an attach is recorded",
	"updatePolicySQL":          "editPolicyOnce records a policy_edit in access_changes_made",
	"insertServiceAccountSQL":  "not a grant: a new account holds nothing until it is attached, and its keys are credentials an undo revokes",
	"disableServiceAccountSQL": "setAccountDisabledAt records a service_account_disabled in access_changes_made",
	"enableServiceAccountSQL":  "setAccountDisabledAt records a service_account_enabled in access_changes_made",
}

// grantWriteDeclarations lists the declaration (const, var or function name) around each grant write
// in the module's non-test Go files.
func grantWriteDeclarations(t *testing.T, root string) map[string]string {
	t.Helper()
	found := map[string]string{}
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return err
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
		if err != nil {
			return err
		}
		for _, decl := range file.Decls {
			for _, name := range grantWritesIn(decl) {
				found[name] = path
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return found
}

func grantWritesIn(decl ast.Decl) []string {
	switch d := decl.(type) {
	case *ast.FuncDecl:
		if writesGrant(d) {
			return []string{d.Name.Name}
		}
	case *ast.GenDecl:
		var names []string
		for _, spec := range d.Specs {
			if value, ok := spec.(*ast.ValueSpec); ok && writesGrant(value) {
				for _, name := range value.Names {
					names = append(names, name.Name)
				}
			}
		}
		return names
	}
	return nil
}

func writesGrant(node ast.Node) bool {
	writes := false
	ast.Inspect(node, func(n ast.Node) bool {
		if lit, ok := n.(*ast.BasicLit); ok && lit.Kind == token.STRING && grantWritePattern.MatchString(lit.Value) {
			writes = true
		}
		return !writes
	})
	return writes
}

// The guard: every SQL that grants a membership, a role or an attachment is named, with how it is
// recorded, so a new add path that records nothing cannot land unnoticed.
func TestEveryGrantWriteIsRecorded(t *testing.T) {
	found := grantWriteDeclarations(t, filepath.Join("..", "..", ".."))
	var unnamed, stale []string
	for name, path := range found {
		if grantWriters[name] == "" {
			unnamed = append(unnamed, name+" ("+path+")")
		}
	}
	for name := range grantWriters {
		if _, ok := found[name]; !ok {
			stale = append(stale, name)
		}
	}
	sort.Strings(unnamed)
	sort.Strings(stale)
	if len(unnamed) > 0 {
		t.Errorf("these write a membership, role or attachment: record the grant in member_grants in the same transaction and name them in grantWriters: %v", unnamed)
	}
	if len(stale) > 0 {
		t.Errorf("grantWriters names declarations that no longer write a grant: %v", stale)
	}
}

// The spelled-out project member queries match memberOfProject, so a change to one reaches the others.
func TestProjectRoleQueriesMatchMemberOfProject(t *testing.T) {
	condition := strings.Join(strings.Fields(memberOfProject), " ")
	for name, query := range map[string]string{"lock": lockProjectMemberSQL, "set": setProjectRoleSQL} {
		if !strings.Contains(strings.Join(strings.Fields(query), " "), condition) {
			t.Errorf("the %s query no longer matches memberOfProject", name)
		}
	}
}
