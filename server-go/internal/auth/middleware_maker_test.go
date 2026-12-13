package auth

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/credgen"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/testutil"
)

// A request that signs in with a token someone made for the account carries that maker, so what the
// request makes for its own account can be taken with the maker's. A token the account made itself
// carries none.
func TestExtractAuth_CarriesTheMakerOfTheTokenItSignedInWith(t *testing.T) {
	for name, tc := range map[string]struct{ createdBy, want string }{
		"made by an admin":       {"admin-a", "admin-a"},
		"made by the owner":      {"", ""},
		"made by a service key":  {"service-account:sa-1", "service-account:sa-1"},
		"made before the column": {"", ""},
	} {
		t.Run(name, func(t *testing.T) {
			raw := testutil.FixtureToken("maker-" + name)
			lookup := &stubLookup{
				token: &domain.AccessToken{TokenHash: HashToken(raw), UserID: "svc-1", RootMaker: tc.createdBy},
				user:  &domain.User{ID: "svc-1", Active: true, Role: "user"},
			}
			var got string
			h := ExtractAuth(lookup)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				got = credgen.MakerOf(r.Context(), "svc-1")
			}))
			req := httptest.NewRequest("GET", "/", nil)
			req.Header.Set("Authorization", testTokenBearer+raw)
			h.ServeHTTP(httptest.NewRecorder(), req)
			if got != tc.want {
				t.Fatalf("maker of what the request makes for its own account = %q, want %q", got, tc.want)
			}
		})
	}
}

// The request also records the token it signed in with, so a write made through it can hold that token's row.
func TestExtractAuth_RecordsTheSignInTokenOfAMadeToken(t *testing.T) {
	raw := testutil.FixtureToken("maker-hash")
	lookup := &stubLookup{
		token: &domain.AccessToken{TokenHash: HashToken(raw), UserID: "svc-1", RootMaker: "admin-a"},
		user:  &domain.User{ID: "svc-1", Active: true, Role: "user"},
	}
	var got string
	h := ExtractAuth(lookup)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = credgen.MakerTokenOf(r.Context())
	}))
	req := httptest.NewRequest("GET", "/", nil)
	req.Header.Set("Authorization", testTokenBearer+raw)
	h.ServeHTTP(httptest.NewRecorder(), req)
	if got != HashToken(raw) {
		t.Fatalf("the request records sign-in token %q, want %q", got, HashToken(raw))
	}
}
