package iam

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

func documentWithResources(statements, perStatement int) string {
	one := make([]string, perStatement)
	for i := range one {
		one[i] = fmt.Sprintf(`"project/prj-a/app/a%d"`, i)
	}
	body := `{"effect":"allow","actions":["app:Get"],"resources":[` + strings.Join(one, ",") + `]}`
	list := make([]string, statements)
	for i := range list {
		list[i] = body
	}
	return `{"version":1,"statements":[` + strings.Join(list, ",") + `]}`
}

func TestResourceCapsRefuseALargeDocument(t *testing.T) {
	cases := map[string]struct {
		statements, perStatement int
		refused                  bool
	}{
		"at the statement cap":      {1, MaxResourcesPerStatement, false},
		"over the statement cap":    {1, MaxResourcesPerStatement + 1, true},
		"at the document cap":       {2, MaxResourcesPerDocument / 2, false},
		"over the document cap":     {3, MaxResourcesPerDocument/2 - 1, true},
		"many statements, few each": {4, 5, false},
	}
	for name, one := range cases {
		raw := documentWithResources(one.statements, one.perStatement)
		if len(raw) > MaxDocumentBytes {
			t.Fatalf("%s: test document is %d bytes, over the size limit and so no test of the cap", name, len(raw))
		}
		_, err := ParseDocument([]byte(raw))
		var invalid *DocumentError
		if one.refused != errors.As(err, &invalid) {
			t.Errorf("%s: err = %v, refused want %v", name, err, one.refused)
		}
	}
}

func TestContainsBuildsTheHeldSetOncePerCheck(t *testing.T) {
	held := []Grant{{Policy: mustPolicy(t, "held", `{"version":1,"statements":[{"effect":"allow","actions":["app:Get"],"resources":["*"]}]}`), Scope: ProjectScope("prj-a")},
		{Policy: mustPolicy(t, "held2", appDocument("deny", "project/prj-b/*")), Scope: ScopeAll}}
	cost := func(resources int) float64 {
		given := Grant{Policy: mustPolicy(t, "g", documentWithResources(1, resources)), Scope: ScopeAll}
		return testing.AllocsPerRun(20, func() {
			if err := Contains(held, given); err != nil {
				t.Fatal(err)
			}
		})
	}
	small, large := cost(2), cost(MaxResourcesPerStatement)
	if large > small+4 {
		t.Errorf("allocations grew from %v to %v with the resources of the document: the held set is rebuilt per resource", small, large)
	}
}
