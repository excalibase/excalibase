package main

import (
	"reflect"
	"testing"
)

// A role const or a bare string compiles where an authz.Action is asked for, and then is never
// granted: the add-database route refused everyone that way after a merge.
func TestEveryActionArgumentIsADeclaredAction(t *testing.T) {
	t.Parallel()
	problems, err := untypedActionArguments("../..", "./...")
	if err != nil {
		t.Fatal(err)
	}
	for _, problem := range problems {
		t.Error(problem)
	}
}

func TestTheActionScanFindsRolesAndLiteralsPassedAsActions(t *testing.T) {
	problems, err := untypedActionArguments("testdata/actionargs", "./...")
	if err != nil {
		t.Fatal(err)
	}
	// Line 30 ("" is no action) and line 32 (an explicit conversion) are not reported.
	want := []string{
		"handler/handler.go:14: const domain.OrgRoleAdmin (untyped string) is passed as an authz.Action",
		"handler/handler.go:16: string literal \"database:Create\" is passed as an authz.Action",
		"handler/handler.go:18: const domain.OrgRoleAdmin (untyped string) is passed as an authz.Action",
		"handler/handler.go:20: const domain.OrgRoleAdmin (untyped string) is passed as an authz.Action",
		"handler/handler.go:22: const domain.OrgRoleAdmin (untyped string) is passed as an authz.Action",
		"handler/handler.go:24: const domain.OrgRoleAdmin (untyped string) is passed as an authz.Action",
		"handler/handler.go:26: const domain.OrgRoleAdmin (untyped string) is passed as an authz.Action",
		"handler/handler.go:28: const domain.OrgRoleAdmin (untyped string) is passed as an authz.Action",
	}
	if !reflect.DeepEqual(problems, want) {
		t.Fatalf("problems =\n%q\nwant\n%q", problems, want)
	}
}
