package handler

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/totp"
)

// A provider sign-in must not be a way round the second step.
func TestOAuthSignInOfAnAccountWithTwoStepOpensNoSessionUntilTheCode(t *testing.T) {
	h := newOAuthHarness(t, false)
	now := time.Now()
	h.users.users["u-dev"] = &domain.User{ID: "u-dev", Username: "dev", Email: "dev@example.com", Active: true, EmailVerifiedAt: &now, Kind: domain.UserKindHuman}
	h.links.users["u-dev"] = "dev@example.com"

	store, vault := newFakeMFAStore(), &fakeMFAVault{data: map[string]map[string]string{}}
	secret, _ := totp.NewSecret()
	vault.data[studioMFAVaultPath("u-dev")] = map[string]string{"secret": secret}
	store.factors["u-dev"] = &domain.StudioMFA{UserID: "u-dev", EnrolledAt: &now}
	second := NewStudioMFAHandler(store, vault, h.auth)
	h.auth.SetStudioMFA(second)
	h.router.Post("/api/auth/login/mfa", second.CompleteLogin)

	callback := h.callback("st4te")
	next := redirectedTo(t, callback)
	if next.Query().Get("mfa") != "required" {
		t.Fatalf("the redirect must say a code is needed: %s", next)
	}
	if sessionCookie(callback) != nil || len(h.tokens.tokens) != 0 {
		t.Fatal("the provider alone must not open a session")
	}
	var interim *http.Cookie
	for _, c := range callback.Result().Cookies() {
		if c.Name == auth.CookieName(studioMFACookie) {
			interim = c
		}
	}
	if interim == nil || strings.Contains(next.String(), interim.Value) {
		t.Fatal("the interim token travels in an httpOnly cookie, never in the redirect URL")
	}

	code, _ := totp.Code(secret, time.Now())
	req := httptest.NewRequest(http.MethodPost, mfaStepPath, strings.NewReader(`{"code":"`+code+`"}`))
	req.AddCookie(interim)
	done := httptest.NewRecorder()
	h.router.ServeHTTP(done, req)
	if done.Code != http.StatusOK || sessionCookie(done) == nil {
		t.Fatalf("second step: %d %s", done.Code, done.Body.String())
	}
}

func TestOAuthSignInStillOpensASessionWhenTwoStepIsOff(t *testing.T) {
	h := newOAuthHarness(t, false)
	h.auth.SetStudioMFA(NewStudioMFAHandler(newFakeMFAStore(), &fakeMFAVault{data: map[string]map[string]string{}}, h.auth))
	callback := h.callback("st4te")
	redirectedTo(t, callback)
	if sessionCookie(callback) == nil {
		t.Fatal("an account without the second step signs in as before")
	}
}

func TestOAuthSignInFailsClosedWhenTheSecondStepCannotBeChecked(t *testing.T) {
	h := newOAuthHarness(t, false)
	store := newFakeMFAStore()
	store.failNext = http.ErrAbortHandler
	h.auth.SetStudioMFA(NewStudioMFAHandler(store, &fakeMFAVault{data: map[string]map[string]string{}}, h.auth))
	callback := h.callback("st4te")
	if sessionCookie(callback) != nil || len(h.tokens.tokens) != 0 {
		t.Fatal("a store error must not let the provider open a session")
	}
}

// The second step comes first: nothing the provider sign-in would do for the account happens before the code.
func TestOAuthSignInWithTwoStepJoinsTheInviteAndGrantsCreditOnlyAfterTheCode(t *testing.T) {
	h := newOAuthHarness(t, false)
	signup := &recordedSignup{}
	h.auth.SetCreditSignup(signup)
	now := time.Now()
	h.users.users["u-dev"] = &domain.User{ID: "u-dev", Username: "dev", Email: "dev@example.com", Active: true, EmailVerifiedAt: &now, Kind: domain.UserKindHuman}
	h.identities.links["github/4242"] = "u-dev"
	h.orgs.tokenHash, h.orgs.email = hashToken("tok"), "dev@example.com"
	h.signIn.inviteHash = hashToken("tok")

	store, vault := newFakeMFAStore(), &fakeMFAVault{data: map[string]map[string]string{}}
	secret, _ := totp.NewSecret()
	vault.data[studioMFAVaultPath("u-dev")] = map[string]string{"secret": secret}
	store.factors["u-dev"] = &domain.StudioMFA{UserID: "u-dev", EnrolledAt: &now}
	second := NewStudioMFAHandler(store, vault, h.auth)
	second.SetAfterSignIn(h.oauth.AfterSecondStep)
	h.auth.SetStudioMFA(second)
	h.router.Post("/api/auth/login/mfa", second.CompleteLogin)

	callback := h.callback("st4te")
	redirectedTo(t, callback)
	if len(signup.grants) != 0 || len(h.orgs.accepted) != 0 {
		t.Fatalf("before the code: grants %v, invites accepted %v", signup.grants, h.orgs.accepted)
	}
	var cookies []*http.Cookie
	for _, c := range callback.Result().Cookies() {
		if c.Value != "" && (c.Name == auth.CookieName(studioMFACookie) || c.Name == auth.CookieName(studioMFAInviteCookie)) {
			cookies = append(cookies, c)
		}
	}
	if len(cookies) != 2 {
		t.Fatalf("the interim token and the invite wait in cookies: %v", cookies)
	}

	code, _ := totp.Code(secret, time.Now())
	req := httptest.NewRequest(http.MethodPost, mfaStepPath, strings.NewReader(`{"code":"`+code+`"}`))
	for _, c := range cookies {
		req.AddCookie(c)
	}
	done := httptest.NewRecorder()
	h.router.ServeHTTP(done, req)
	if done.Code != http.StatusOK || !strings.Contains(done.Body.String(), `"joined":"1"`) {
		t.Fatalf("second step: %d %s", done.Code, done.Body.String())
	}
	if len(signup.grants) != 1 || len(h.orgs.accepted) != 1 {
		t.Fatalf("after the code: grants %v, invites accepted %v", signup.grants, h.orgs.accepted)
	}
}
