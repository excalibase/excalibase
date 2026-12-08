package iam

import (
	"testing"

	"github.com/excalibase/provisioning-poc/internal/authz"
)

func TestDenyWins(t *testing.T) {
	allow := mustPolicy(t, "pol-allow", allowEverything)
	deny := mustPolicy(t, "pol-deny", denyAllApp)
	sameDoc := mustPolicy(t, "pol-same", `{"version":1,"statements":[
		{"effect":"allow","actions":["app:*"],"resources":["*"]},
		{"effect":"deny","actions":["app:Delete"],"resources":["project/prj-a/*"]}]}`)

	orders := [][]Grant{
		{{allow, ScopeAll}, {deny, ScopeAll}},
		{{deny, ScopeAll}, {allow, ScopeAll}},
	}
	for _, grants := range orders {
		if allowed(grants, "app:Deploy", "project/prj-a/app/x") {
			t.Error("an allow beat a deny across policies")
		}
		if !allowed(grants, "site:Get", "project/prj-a/site/x") {
			t.Error("a deny of app:* took site:Get away")
		}
	}
	if allowed(wide(sameDoc), "app:Delete", "project/prj-a/app/x") {
		t.Error("an allow beat a deny inside one policy")
	}
	if !allowed(wide(sameDoc), "app:Delete", "project/prj-b/app/x") {
		t.Error("the deny leaked outside its resources")
	}
	// The deny of every action under every resource still loses to nothing.
	if allowed([]Grant{{allow, ScopeAll}, {mustPolicy(t, "pol-d2", `{"version":1,"statements":[{"effect":"deny","actions":["*"],"resources":["*"]}]}`), ScopeAll}}, "org:Get", "org") {
		t.Error("a total deny was beaten")
	}
}

func TestNoAllowIsDeny(t *testing.T) {
	grants := wide(mustPolicy(t, "pol-1", allowAppDeploy))
	for _, tc := range []struct {
		action   authz.Action
		resource string
	}{{"app:Get", "project/prj-a/app/x"}, {"app:Deploy", "project/prj-b/app/x"}, {"app:Deploy", "org"}} {
		got := Decide(grants, tc.action, tc.resource)
		if got.Allowed || got.Outcome != OutcomeNoAllow {
			t.Errorf("%s on %s: %+v", tc.action, tc.resource, got)
		}
	}
	if Decide(nil, "app:Get", "org").Allowed || Decide([]Grant{}, "app:Get", "org").Allowed {
		t.Error("no grants allowed something")
	}
}

func TestNilUnknownAndMalformedInputDenies(t *testing.T) {
	good := mustPolicy(t, "pol-1", allowEverything)
	cases := map[string]struct {
		grants   []Grant
		action   authz.Action
		resource string
	}{
		"nil policy":        {[]Grant{{nil, ScopeAll}}, "app:Get", "org"},
		"nil beside good":   {[]Grant{{good, ScopeAll}, {nil, ScopeAll}}, "app:Get", "org"},
		"zero grant":        {[]Grant{{}}, "app:Get", "org"},
		"empty scope":       {[]Grant{{good, ""}}, "app:Get", "org"},
		"pattern as scope":  {[]Grant{{good, "project/prj-a/*"}}, "app:Get", "project/prj-a/app/x"},
		"deep scope":        {[]Grant{{good, "project/prj-a/app/x"}}, "app:Get", "project/prj-a/app/x"},
		"org scope":         {[]Grant{{good, "org"}}, "app:Get", "org"},
		"dot scope":         {[]Grant{{good, "project/.."}}, "app:Get", "project/x"},
		"zero-value policy": {[]Grant{{&Policy{}, ScopeAll}}, "app:Get", "org"},
		"unknown action":    {wide(good), "app:Nope", "org"},
		"empty action":      {wide(good), "", "org"},
		"wildcard action":   {wide(good), "*", "org"},
		"service wildcard":  {wide(good), "app:*", "org"},
		"wrong case action": {wide(good), "app:get", "org"},
		"empty resource":    {wide(good), "app:Get", ""},
	}
	for name, tc := range cases {
		func() {
			defer func() {
				if r := recover(); r != nil {
					t.Errorf("%s panicked: %v", name, r)
				}
			}()
			if got := Decide(tc.grants, tc.action, tc.resource); got.Allowed {
				t.Errorf("%s was allowed: %+v", name, got)
			}
		}()
	}
}

func TestAttachmentScopeLimitsBothAllowAndDeny(t *testing.T) {
	allow := mustPolicy(t, "pol-allow", `{"version":1,"statements":[{"effect":"allow","actions":["*"],"resources":["*"]}]}`)
	deny := mustPolicy(t, "pol-deny", `{"version":1,"statements":[{"effect":"deny","actions":["app:*"],"resources":["*"]}]}`)
	inA := ProjectScope("prj-a")

	scopedAllow := []Grant{{allow, inA}}
	for resource, want := range map[string]bool{
		"project/prj-a":        true, // the project is in its own scope
		"project/prj-a/app/x":  true,
		"project/prj-ab":       false, // a sibling sharing a prefix is not
		"project/prj-ab/app/x": false,
		"project/prj-b/app/x":  false,
		"org":                  false,
		"serviceaccount/sa-1":  false,
	} {
		if got := allowed(scopedAllow, "app:Get", resource); got != want {
			t.Errorf("scoped allow on %s: got %v, want %v", resource, got, want)
		}
	}

	both := []Grant{{allow, ScopeAll}, {deny, inA}}
	if allowed(both, "app:Get", "project/prj-a/app/x") || allowed(both, "app:Get", "project/prj-a") {
		t.Error("a scoped deny did not hold inside its scope")
	}
	if !allowed(both, "app:Get", "project/prj-b/app/x") || !allowed(both, "app:Get", "project/prj-ab/app/x") {
		t.Error("a scoped deny reached outside its scope")
	}
}

func TestDecisionNamesTheDecidingStatement(t *testing.T) {
	policy := mustPolicy(t, "pol-1", `{"version":1,"statements":[
		{"effect":"allow","actions":["app:*"],"resources":["*"]},
		{"effect":"allow","actions":["site:Get"],"resources":["*"]},
		{"effect":"deny","actions":["app:Delete"],"resources":["*"]}]}`)
	got := Decide(wide(policy), "site:Get", "org")
	if !got.Allowed || got.Outcome != OutcomeAllow || got.PolicyID != "pol-1" || got.PolicyVersion != 1 || got.Statement != 1 {
		t.Errorf("allow: %+v", got)
	}
	got = Decide(wide(policy), "app:Delete", "org")
	if got.Allowed || got.Outcome != OutcomeExplicitDeny || got.PolicyID != "pol-1" || got.Statement != 2 {
		t.Errorf("deny: %+v", got)
	}
	got = Decide(wide(policy), "iam:ListMembers", "org")
	if got.Allowed || got.Outcome != OutcomeNoAllow || got.PolicyID != "" || got.Statement != -1 {
		t.Errorf("no allow: %+v", got)
	}
	// Whichever order the policies come in, the same statement is named.
	other := mustPolicy(t, "pol-0", `{"version":1,"statements":[{"effect":"allow","actions":["site:Get"],"resources":["*"]}]}`)
	one := Decide([]Grant{{policy, ScopeAll}, {other, ScopeAll}}, "site:Get", "org")
	two := Decide([]Grant{{other, ScopeAll}, {policy, ScopeAll}}, "site:Get", "org")
	if one != two {
		t.Errorf("the deciding statement depends on order: %+v vs %+v", one, two)
	}
}
