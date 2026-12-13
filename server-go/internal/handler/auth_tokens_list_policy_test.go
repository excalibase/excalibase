package handler

import (
	"testing"

	"github.com/excalibase/provisioning-poc/internal/auth"
)

// narrowTo gives a stored token a key policy of the org.
func narrowTo(f *tokenFixture, raw, policyID, orgID string) {
	row := f.ts.tokens[auth.HashToken(raw)]
	row.PolicyRef, row.PolicyOrgID = policyID, orgID
}

// EXC-981: a key with a policy lists only the keys of that same policy, the ones it may rotate or revoke; the
// owner's full keys and keys of another org's policy are not named to it. A session still lists them all.
func TestListTokens_AKeyWithAPolicyListsOnlyKeysOfItsPolicy(t *testing.T) {
	f := newTokenFixture(t)
	caller := f.mint("caller-a", tokenUser, scopesRead, nil)
	narrowTo(f, caller, "pol-a", "org-a")
	narrowTo(f, f.mint("sibling-a", tokenUser, scopesRead, nil), "pol-a", "org-a")
	narrowTo(f, f.mint("other-b", tokenUser, scopesRead, nil), "pol-b", "org-b")
	f.mint("full", tokenUser, scopesRead, nil)
	session := f.mint("studio-session", tokenUser, auth.ScopeSession, nil)

	names := viewNames(listTokenViews(t, f, caller))
	if !names["caller-a"] || !names["sibling-a"] || names["other-b"] || names["full"] || len(names) != 2 {
		t.Fatalf("a key of pol-a lists %v, want only caller-a and sibling-a", names)
	}
	if names = viewNames(listTokenViews(t, f, session)); !names["other-b"] || !names["full"] || !names["caller-a"] {
		t.Fatalf("a session lists %v, want every key", names)
	}
}
