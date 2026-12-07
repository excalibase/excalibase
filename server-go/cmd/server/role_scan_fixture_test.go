package main

import (
	"strings"
	"testing"
)

func fixtureUses(t *testing.T) map[string][]string {
	t.Helper()
	uses, err := scanRoleUses("testdata/rolescan", "./...")
	if err != nil {
		t.Fatal(err)
	}
	byFunction := map[string][]string{}
	for _, use := range uses {
		if use.pkg != "bypass" {
			continue
		}
		byFunction[use.function] = append(byFunction[use.function], use.what)
	}
	return byFunction
}

// Each of these passed the old line-matching scan; each must be found.
func TestScanFindsWhatTheOldRegexMissed(t *testing.T) {
	want := map[string]string{
		"LiteralOnTheRight":        ".OrgMember.Role read",
		"ConstantOnTheLeft":        "OrgRoleAdmin referenced",
		"SwitchOnTheRole":          "literal \"owner\" compared",
		"MethodValueNeverCalled":   "RoleAtLeast referenced",
		"HelperCalledDirectly":     "roleHolds referenced",
		"RoleCopiedToALocal":       ".OrgMember.Role read",
		"RoleOfAnOrg":              ".Org.Role read",
		"RoleTypedAsOrgRole":       ".Role of type OrgRole read",
		"LiteralComparedToAnyName": "literal \"viewer\" compared",
	}
	found := fixtureUses(t)
	for function, what := range want {
		if !strings.Contains(strings.Join(found[function], "|"), what) {
			t.Errorf("%s: found %q, want %q", function, found[function], what)
		}
	}
}

func TestScanLeavesOtherRolesAlone(t *testing.T) {
	found := fixtureUses(t)
	for _, function := range []string{"ProjectRoleIsAnotherLadder", "NothingToDoWithRoles"} {
		if len(found[function]) != 0 {
			t.Errorf("%s is not an org-role read, found %q", function, found[function])
		}
	}
}

// An allowance names a package and a function, so a check weakened in an
// allowed function is the same key but another function in that file is not.
func TestScanKeysByPackageAndFunction(t *testing.T) {
	uses, err := scanRoleUses("testdata/rolescan", "./...")
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Join(keys(uses), "\n")
	for _, want := range []string{"bypass:LiteralOnTheRight", "bypass:Access.RoleAtLeast", "domain:(package)"} {
		if !strings.Contains(got, want) {
			t.Errorf("no key %q in\n%s", want, got)
		}
	}
	if strings.Contains(got, "bypass:NothingToDoWithRoles") {
		t.Error("a function with no role read has a key")
	}
}
