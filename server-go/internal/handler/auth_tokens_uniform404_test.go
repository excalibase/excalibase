package handler

import (
	"net/http"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/auth"
)

// Another account's key answers exactly as a made-up id does, so an id confirms nothing (EXC-1070).
func TestAnotherAccountsKeyAnswersLikeAMadeUpOne(t *testing.T) {
	f := newTokenFixture(t)
	stranger := f.mint(nameCaller, tokenUser, "", nil)
	victim := f.mint("victim", tokenOtherUser, "", nil)
	existing := routeAuthTokens + "/" + auth.HashToken(victim)
	madeUp := routeAuthTokens + "/" + auth.HashToken("never-minted")
	calls := []struct{ method, suffix, body string }{
		{http.MethodPost, rotateSuffix, `{}`},
		{http.MethodPost, shortenSuffix, `{"expiresInSeconds":60}`},
		{http.MethodDelete, "", ""},
	}
	for _, call := range calls {
		got := doAuthRequest(f.r, call.method, existing+call.suffix, stranger, call.body)
		want := doAuthRequest(f.r, call.method, madeUp+call.suffix, stranger, call.body)
		if want.Code != http.StatusNotFound || got.Code != want.Code || got.Body.String() != want.Body.String() {
			t.Errorf("%s %s: existing %d %s, made up %d %s", call.method, call.suffix, got.Code, got.Body, want.Code, want.Body)
		}
	}
	if f.meStatus(victim) != http.StatusOK {
		t.Error("the other account's key must still work")
	}
}
