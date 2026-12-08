package iam

import (
	"strings"
	"testing"
)

func TestResourceGrammar(t *testing.T) {
	long := strings.Repeat("a", 65)
	okSeg := strings.Repeat("a", 64)
	validNames := []string{"org", "project/prj-a", "project/prj-a/database/db_1.x", "project/p/bucket/" + okSeg, "serviceaccount/sa-1", "policy/A.b-c_d"}
	for _, name := range validNames {
		if !ValidResource(name) {
			t.Errorf("request %q refused", name)
		}
		if _, err := parsePattern(name); err != nil {
			t.Errorf("pattern %q refused: %v", name, err)
		}
		if _, err := parsePattern(name + "/*"); err != nil {
			t.Errorf("pattern %q refused: %v", name+"/*", err)
		}
	}
	badNames := []string{"", "/", "/project", "project/", "project//a", "project/./a", "project/../a", "project/..", ".", "..",
		"project/a b", "project/a\x00", "project/é", "project/a\n", "project/" + long, "project/a*", "project/*a", "project/a/*/b",
		"*/a", "**", "project/**", "project/a/**", "project/a//*", " project", "project\\a", "project/a?x", "project/a%2e"}
	for _, name := range badNames {
		if ValidResource(name) {
			t.Errorf("request %q accepted", name)
		}
	}
	// A star is a wildcard only as the whole pattern or as the last segment.
	for _, pattern := range []string{"", "*/*", "project/*/app", "project/a*", "project/**", "/*", "project//*", "project/../*", "./*", "Project/*x"} {
		if _, err := parsePattern(pattern); err == nil {
			t.Errorf("pattern %q accepted", pattern)
		}
	}
	if _, err := parsePattern("*"); err != nil {
		t.Errorf("the lone star refused: %v", err)
	}
}

func TestResourcesAreCaseSensitive(t *testing.T) {
	grants := wide(mustPolicy(t, "pol-1", `{"version":1,"statements":[{"effect":"allow","actions":["app:Get"],"resources":["project/prj-a/*"]}]}`))
	if !allowed(grants, "app:Get", "project/prj-a/app/x") {
		t.Fatal("exact case refused")
	}
	for _, resource := range []string{"project/PRJ-A/app/x", "Project/prj-a/app/x"} {
		if allowed(grants, "app:Get", resource) {
			t.Errorf("%s matched across case", resource)
		}
	}
}

func TestPrefixDoesNotMatchSibling(t *testing.T) {
	grants := wide(mustPolicy(t, "pol-1", `{"version":1,"statements":[{"effect":"allow","actions":["app:Get"],"resources":["project/prj-a/*"]}]}`))
	cases := map[string]bool{
		"project/prj-a/app/x":  true,
		"project/prj-a/app":    true,
		"project/prj-a/x":      true,
		"project/prj-a":        false, // X/* never matches X
		"project/prj-ab":       false,
		"project/prj-ab/app/x": false,
		"project/prj-a-b/x":    false,
		"project/prj-":         false,
		"project":              false,
		"org":                  false,
	}
	for resource, want := range cases {
		if got := allowed(grants, "app:Get", resource); got != want {
			t.Errorf("%s: got %v, want %v", resource, got, want)
		}
	}
}

func TestBadRequestResourcesAreDeniedEvenByAStar(t *testing.T) {
	grants := wide(mustPolicy(t, "pol-1", allowEverything))
	for _, resource := range []string{"", "*", "project/*", "project/../x", "project//x", "project/./x", "/", "project/a b", "org/", "/org", "project/a\x00"} {
		if allowed(grants, "org:Get", resource) {
			t.Errorf("resource %q was allowed", resource)
		}
	}
	denied := Decide(grants, "org:Get", "project/..")
	if denied.Outcome != OutcomeInvalidInput {
		t.Errorf("outcome %q, want invalid input", denied.Outcome)
	}
}
