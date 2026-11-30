package routepolicy

import "testing"

// EXC-730: a session-only route refuses every narrowed token already, so the
// row must say so; a SessionOnly row that did not would be expected to admit a
// token the route never sees.
func TestSessionOnlyRowsAreUnrestrictedSessionRoutes(t *testing.T) {
	count := 0
	for _, row := range Table() {
		if !row.SessionOnly {
			continue
		}
		count++
		if row.Auth != AuthSession || !row.Unrestricted {
			t.Errorf("%s is SessionOnly but is not an unrestricted session route", row.Pattern)
		}
	}
	if count < 10 {
		t.Fatalf("only %d session-only rows; the marking was lost", count)
	}
}

func TestNonSessionCredentialIsRefusedOnASessionOnlyRow(t *testing.T) {
	row := Row{Auth: AuthSession, SessionOnly: true, Unrestricted: true, Param: ParamNone, Methods: []string{"GET"}}
	if got := Expect(row, "GET", Principal{Name: "legacy", NonSession: true}); got != Deny403 {
		t.Fatalf("a legacy token on a session-only row: got %s, want 403", got)
	}
	if got := Expect(row, "GET", Principal{Name: "session"}); got != Allow {
		t.Fatalf("a session on a session-only row: got %s, want allow", got)
	}
}
