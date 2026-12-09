package iam

import (
	"errors"
	"testing"
)

func appDocument(effect, resource string) string {
	return `{"version":1,"statements":[{"effect":"` + effect + `","actions":["app:Deploy"],"resources":["` + resource + `"]}]}`
}

func TestContainsTable(t *testing.T) {
	wholeOrg := wide(mustPolicy(t, "held", appDocument("allow", "*")))
	oneProject := wide(mustPolicy(t, "held", appDocument("allow", "project/prj-a/*")))
	scoped := []Grant{{Policy: mustPolicy(t, "held", appDocument("allow", "*")), Scope: ProjectScope("prj-a")}}
	withDeny := append(wide(mustPolicy(t, "held", appDocument("allow", "*"))), Grant{Policy: mustPolicy(t, "den", appDocument("deny", "project/prj-b/*")), Scope: ScopeAll})
	denyInside := append(wide(mustPolicy(t, "held", appDocument("allow", "*"))), Grant{Policy: mustPolicy(t, "den", appDocument("deny", "project/prj-b/app/x")), Scope: ScopeAll})
	cases := map[string]struct {
		held    []Grant
		given   Grant
		beyond  bool
		denied  bool
		message string
	}{
		"equal":                     {held: wholeOrg, given: Grant{Policy: mustPolicy(t, "g", appDocument("allow", "*")), Scope: ScopeAll}},
		"narrower resource":         {held: wholeOrg, given: Grant{Policy: mustPolicy(t, "g", appDocument("allow", "project/prj-a/*")), Scope: ScopeAll}},
		"wider resource":            {held: oneProject, given: Grant{Policy: mustPolicy(t, "g", appDocument("allow", "*")), Scope: ScopeAll}, beyond: true},
		"sibling project":           {held: oneProject, given: Grant{Policy: mustPolicy(t, "g", appDocument("allow", "project/prj-ab/*")), Scope: ScopeAll}, beyond: true},
		"same project by exact":     {held: oneProject, given: Grant{Policy: mustPolicy(t, "g", appDocument("allow", "project/prj-a/app/x")), Scope: ScopeAll}},
		"project itself":            {held: oneProject, given: Grant{Policy: mustPolicy(t, "g", appDocument("allow", "project/prj-a")), Scope: ScopeAll}, beyond: true},
		"scope narrows the given":   {held: oneProject, given: Grant{Policy: mustPolicy(t, "g", appDocument("allow", "project/prj-a/*")), Scope: ProjectScope("prj-a")}},
		"scope reaches the project": {held: oneProject, given: Grant{Policy: mustPolicy(t, "g", appDocument("allow", "*")), Scope: ProjectScope("prj-a")}, beyond: true},
		"scope on another project":  {held: oneProject, given: Grant{Policy: mustPolicy(t, "g", appDocument("allow", "*")), Scope: ProjectScope("prj-b")}, beyond: true},
		"held scope covers project": {held: scoped, given: Grant{Policy: mustPolicy(t, "g", appDocument("allow", "project/prj-a/*")), Scope: ScopeAll}},
		"held scope not the org":    {held: scoped, given: Grant{Policy: mustPolicy(t, "g", appDocument("allow", "*")), Scope: ScopeAll}, beyond: true},
		"another action":            {held: wholeOrg, given: Grant{Policy: mustPolicy(t, "g", `{"version":1,"statements":[{"effect":"allow","actions":["app:Delete"],"resources":["*"]}]}`), Scope: ScopeAll}, beyond: true},
		"service wildcard":          {held: wholeOrg, given: Grant{Policy: mustPolicy(t, "g", `{"version":1,"statements":[{"effect":"allow","actions":["app:*"],"resources":["*"]}]}`), Scope: ScopeAll}, beyond: true},
		"own deny overlaps":         {held: withDeny, given: Grant{Policy: mustPolicy(t, "g", appDocument("allow", "project/prj-b/*")), Scope: ScopeAll}, beyond: true, denied: true},
		"own deny inside it":        {held: denyInside, given: Grant{Policy: mustPolicy(t, "g", appDocument("allow", "project/prj-b/*")), Scope: ScopeAll}, beyond: true, denied: true},
		"own deny elsewhere":        {held: withDeny, given: Grant{Policy: mustPolicy(t, "g", appDocument("allow", "project/prj-a/*")), Scope: ScopeAll}},
		"a deny gives nothing":      {held: oneProject, given: Grant{Policy: mustPolicy(t, "g", appDocument("deny", "*")), Scope: ScopeAll}},
		"nothing held":              {held: nil, given: Grant{Policy: mustPolicy(t, "g", appDocument("allow", "project/prj-a/*")), Scope: ScopeAll}, beyond: true},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			err := Contains(tc.held, tc.given)
			var beyond *BeyondError
			if got := errors.As(err, &beyond); got != tc.beyond {
				t.Fatalf("Contains = %v, want beyond=%v", err, tc.beyond)
			}
			if tc.beyond && beyond.Denied != tc.denied {
				t.Fatalf("denied = %v, want %v (%v)", beyond.Denied, tc.denied, err)
			}
		})
	}
}

func TestContainsNeverUnionsTwoStatements(t *testing.T) {
	held := []Grant{
		{Policy: mustPolicy(t, "a", appDocument("allow", "project/prj-a/*")), Scope: ScopeAll},
		{Policy: mustPolicy(t, "b", appDocument("allow", "project/prj-b/*")), Scope: ScopeAll},
	}
	given := Grant{Policy: mustPolicy(t, "g", `{"version":1,"statements":[{"effect":"allow","actions":["app:Deploy"],"resources":["project/prj-a/*","project/prj-b/*"]}]}`), Scope: ScopeAll}
	if err := Contains(held, given); err != nil {
		t.Fatalf("each resource is covered by its own statement: %v", err)
	}
}

func TestContainsRefusesAMissingPolicy(t *testing.T) {
	if err := Contains(wide(mustPolicy(t, "h", allowEverything)), Grant{}); err == nil {
		t.Fatal("a grant with no policy was contained")
	}
}
