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
		"LiteralOnTheRight":          ".OrgMember.Role read",
		"ConstantOnTheLeft":          "OrgRoleAdmin referenced",
		"SwitchOnTheRole":            "literal \"owner\" compared",
		"MethodValueNeverCalled":     "RoleAtLeast referenced",
		"HelperCalledDirectly":       "roleHolds referenced",
		"RoleCopiedToALocal":         ".OrgMember.Role read",
		"RoleOfAnOrg":                ".Org.Role read",
		"RoleTypedAsOrgRole":         ".Role of type OrgRole read",
		"LiteralComparedToARoleName": "literal \"viewer\" compared",
		"ThroughAnAlias":             ".OrgMember.Role read",
		"ThroughADefinedType":        ".OrgMember.Role read",
		"ThroughEmbedding":           ".OrgMember.Role read",
		"NamedConstant":              "literal \"admin\" compared",
		"Parenthesised":              "literal \"admin\" compared",
		"EqualFoldArgument":          "literal \"owner\" compared",
		"MapLiteralKeys":             "literal \"viewer\" compared",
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
	for _, function := range []string{"ProjectRoleIsAnotherLadder", "NothingToDoWithRoles", "NotARoleVariable", "OneKeyIsNotARoleTable"} {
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
	for _, want := range []string{"bypass:LiteralOnTheRight", "bypass:Access.RoleAtLeast", "bypass:Pair.RoleAtLeast", "bypass:var PackageLevelVar", "domain:const OrgRoleOwner"} {
		if !strings.Contains(got, want) {
			t.Errorf("no key %q in\n%s", want, got)
		}
	}
	for _, bare := range []string{"bypass:RoleAtLeast\n", "(package)"} {
		if strings.Contains(got+"\n", bare) {
			t.Errorf("a generic method or package-level code is keyed loosely (%q) in\n%s", bare, got)
		}
	}
	if strings.Contains(got, "bypass:NothingToDoWithRoles") {
		t.Error("a function with no role read has a key")
	}
}

// A stale allowance and an unallowed read are both reported, so the check
// cannot be switched off by loosening either side.
func TestRoleReadProblemsNamesBothDirections(t *testing.T) {
	uses := []roleUse{{"p", "reads", "x"}, {"p", "allowed", "x"}}
	allowed := map[string]string{"p:allowed": "why", "p:gone": "why"}
	problems := roleReadProblems(uses, allowed)
	if len(problems) != 2 {
		t.Fatalf("got %v, want one unallowed read and one stale allowance", problems)
	}
	if !strings.Contains(problems[0], "p:reads") || !strings.Contains(problems[1], "p:gone") {
		t.Errorf("got %v", problems)
	}
	if got := roleReadProblems(uses[1:], map[string]string{"p:allowed": "why"}); len(got) != 0 {
		t.Errorf("a matching allowance reported %v", got)
	}
}
