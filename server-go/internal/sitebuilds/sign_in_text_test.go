package sitebuilds

import (
	"strings"
	"testing"
)

// The MCP tools tell a missing git-host sign-in from a role refusal by these words, so the
// refusal the routes give for it must keep starting with them.
func TestErrNotAuthorized_StartsWithTheSignInWords(t *testing.T) {
	if !strings.HasPrefix(ErrNotAuthorized.Error(), SignInRequired) {
		t.Errorf("%q does not start with %q", ErrNotAuthorized, SignInRequired)
	}
}
