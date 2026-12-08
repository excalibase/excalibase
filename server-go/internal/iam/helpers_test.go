package iam

import (
	"testing"

	"github.com/excalibase/provisioning-poc/internal/authz"
)

func mustPolicy(t testing.TB, id, document string) *Policy {
	t.Helper()
	doc, err := ParseDocument([]byte(document))
	if err != nil {
		t.Fatalf("parse %s: %v", id, err)
	}
	policy, err := Compile(id, 1, doc)
	if err != nil {
		t.Fatalf("compile %s: %v", id, err)
	}
	return policy
}

func wide(policy *Policy) []Grant { return []Grant{{Policy: policy, Scope: ScopeAll}} }

func allowed(grants []Grant, action authz.Action, resource string) bool {
	return Decide(grants, action, resource).Allowed
}

const (
	allowAppDeploy  = `{"version":1,"statements":[{"effect":"allow","actions":["app:Deploy"],"resources":["project/prj-a/*"]}]}`
	denyAllApp      = `{"version":1,"statements":[{"effect":"deny","actions":["app:*"],"resources":["*"]}]}`
	allowEverything = `{"version":1,"statements":[{"effect":"allow","actions":["*"],"resources":["*"]}]}`
)

func authzAction(name string) authz.Action { return authz.Action(name) }
