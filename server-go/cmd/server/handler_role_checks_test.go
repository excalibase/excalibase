package main

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// roleCheck matches code that asks which role a caller has instead of which
// action they hold.
var roleCheck = regexp.MustCompile(`RoleAtLeast\(|HasOrgPermission\(|\.Role [!=]= domain\.OrgRole`)

// roleChecksKept is every place a role is still read on purpose, with how many
// lines do so. Anything else asks for a named action, so a policy can answer it.
var roleChecksKept = map[string]int{
	"internal/auth/org_rbac.go":             2, // the ladder itself
	"internal/routepolicy/action_roles.go":  1, // the one place a role answers for an action
	"internal/routepolicy/expect.go":        1, // what the table expects of the route gate
	"internal/middleware/project_access.go": 4, // RoleAtLeast, May answering through it, and the route gate holding the row's role
	"internal/handler/ai_activity.go":       1, // compares two members: only an owner revokes an owner's or admin's token
	"internal/handler/project_rights.go":    2, // reports the caller's role to Studio
}

func TestHandlerChecksUseNamedActions(t *testing.T) {
	found := map[string]int{}
	for _, root := range []string{"../../internal", "../../cmd"} {
		countRoleChecks(t, root, found)
	}
	for path, count := range found {
		if kept := roleChecksKept[path]; count != kept {
			t.Errorf("%s reads a role on %d lines, %d are allowed: ask for a named action (access.May, routepolicy.RoleHolds)", path, count, kept)
		}
	}
	for path, kept := range roleChecksKept {
		if found[path] == 0 {
			t.Errorf("%s no longer reads a role; drop its allowance of %d", path, kept)
		}
	}
}

// countRoleChecks adds, per source file under root, the lines that read a role.
func countRoleChecks(t *testing.T, root string, found map[string]int) {
	t.Helper()
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return err
		}
		if count := roleCheckLines(t, path); count > 0 {
			found[filepath.ToSlash(strings.TrimPrefix(path, "../../"))] = count
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// roleCheckLines counts the code lines of the file that read a role.
func roleCheckLines(t *testing.T, path string) int {
	t.Helper()
	source, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, line := range strings.Split(string(source), "\n") {
		if !strings.HasPrefix(strings.TrimSpace(line), "//") && roleCheck.MatchString(line) {
			count++
		}
	}
	return count
}
