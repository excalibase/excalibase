package handler

import (
	"bytes"
	"encoding/json"
	"errors"
	"github.com/excalibase/provisioning-poc/internal/features"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

func TestInfo_FlagsOffDefaultsAllowNewUsersTrue(t *testing.T) {
	f := setupSignInHandler(t)
	w := doJSON(f.router, http.MethodGet, testOAuthInfo, nil)
	body := decodeObject(t, w.Body.Bytes())
	if got, ok := body["allowNewUsers"]; !ok || got != true {
		t.Fatalf("allowNewUsers = %v (present %v): %s", got, ok, w.Body.String())
	}
}

func TestInfo_FlagsOffUnreadablePolicyIs503(t *testing.T) {
	f := setupSignInHandler(t)
	f.signIn.err = errors.New("pq: connection reset")
	if w := doJSON(f.router, http.MethodGet, testOAuthInfo, nil); w.Code != http.StatusServiceUnavailable {
		t.Fatalf("got %d", w.Code)
	}
}

func TestInfo_FlagOnCarriesStoredAllowNewUsersFalse(t *testing.T) {
	f := setupOAuthHandler(t, true)
	f.signIn.signIn[testOAuthProject] = domain.ProjectAuthSignIn{RedirectURLs: []string{}, AllowNewUsers: false}
	w := doJSON(f.router, http.MethodGet, testOAuthInfo, nil)
	body := decodeObject(t, w.Body.Bytes())
	if body["allowNewUsers"] != false || body["redirectUrls"] == nil || body["oauthProviders"] == nil {
		t.Fatalf("info = %s", w.Body.String())
	}
}

func TestAuthSettings_FlagsOffPutWithoutSwitchKeepsIt(t *testing.T) {
	f := setupSignInHandler(t)
	f.signIn.signIn[testOAuthProject] = domain.ProjectAuthSignIn{RedirectURLs: []string{}, AllowNewUsers: false}
	doJSON(f.router, http.MethodPut, testOAuthSettings, map[string]any{"siteUrl": "https://app.example.com"})
	if f.signIn.signIn[testOAuthProject].AllowNewUsers {
		t.Fatal("an older Studio's PUT reopened registration")
	}
}

func TestAuthSettings_FlagsOffPolicyStoreFailuresAre500(t *testing.T) {
	f := setupSignInHandler(t)
	f.signIn.err = errors.New("pq: connection reset")
	if w := doJSON(f.router, http.MethodGet, testOAuthSettings, nil); w.Code != http.StatusInternalServerError {
		t.Fatalf("GET: %d", w.Code)
	}
	for name, body := range map[string]map[string]any{
		"with the switch":    {"siteUrl": "", "allowNewUsers": false},
		"without the switch": {"siteUrl": ""},
	} {
		if w := doJSON(f.router, http.MethodPut, testOAuthSettings, body); w.Code != http.StatusInternalServerError {
			t.Fatalf("PUT %s: %d", name, w.Code)
		}
	}
}

func TestAuthSettings_FlagsOffPutRefusesNothingTheSwitchBreaks(t *testing.T) {
	f := setupSignInHandler(t)
	f.settings.err = errors.New("pq: connection reset")
	if w := doJSON(f.router, http.MethodGet, testOAuthSettings, nil); w.Code != http.StatusInternalServerError {
		t.Fatalf("GET: %d", w.Code)
	}
}

func putAs(f oauthFixture, role string, body map[string]any) *httptest.ResponseRecorder {
	raw, _ := json.Marshal(body)
	req := httptest.NewRequest(http.MethodPut, testOAuthSettings, bytes.NewReader(raw))
	req.Header.Set(testRoleHeader, role)
	w := httptest.NewRecorder()
	f.router.ServeHTTP(w, req)
	return w
}

// With the flags off the route needs only Developer, so the switch carries its own Admin rule.
type roleStep struct {
	name      string
	role      string
	body      map[string]any
	wantCode  int
	wantAllow bool // the stored switch after the step
}

// The steps run in order against one project that starts open.
var allowNewUsersRoleSteps = []roleStep{
	{"developer closing sign-ups", domain.OrgRoleDeveloper, map[string]any{"siteUrl": "", "allowNewUsers": false}, http.StatusForbidden, true},
	{"developer sending the stored value", domain.OrgRoleDeveloper, map[string]any{"siteUrl": "https://a.example.com", "allowNewUsers": true}, http.StatusOK, true},
	{"developer omitting the switch", domain.OrgRoleDeveloper, map[string]any{"siteUrl": "https://b.example.com"}, http.StatusOK, true},
	{"admin closing sign-ups", domain.OrgRoleAdmin, map[string]any{"siteUrl": "", "allowNewUsers": false}, http.StatusOK, false},
	{"developer reopening sign-ups", domain.OrgRoleDeveloper, map[string]any{"siteUrl": "", "allowNewUsers": true}, http.StatusForbidden, false},
}

func TestAuthSettings_ChangingAllowNewUsersNeedsAdminWhateverTheFlags(t *testing.T) {
	for name, flags := range map[string][]features.Feature{"flags off": nil, "flags on": {}} {
		t.Run(name, func(t *testing.T) {
			f := setupSignInHandler(t, flags...)
			f.signIn.signIn[testOAuthProject] = domain.ProjectAuthSignIn{RedirectURLs: []string{}, AllowNewUsers: true}
			for _, step := range allowNewUsersRoleSteps {
				runRoleStep(t, f, step)
			}
		})
	}
}

func runRoleStep(t *testing.T, f oauthFixture, step roleStep) {
	t.Helper()
	w := putAs(f, step.role, step.body)
	if w.Code != step.wantCode {
		t.Fatalf("%s: %d %s", step.name, w.Code, w.Body.String())
	}
	if got := f.signIn.signIn[testOAuthProject].AllowNewUsers; got != step.wantAllow {
		t.Fatalf("%s: the stored switch is %v, want %v", step.name, got, step.wantAllow)
	}
}

func TestAuthSettings_AllowNewUsersRoleCheckFailsClosedOnAnUnreadablePolicy(t *testing.T) {
	f := setupSignInHandler(t)
	f.signIn.err = errors.New("pq: connection reset")
	if w := putAs(f, domain.OrgRoleDeveloper, map[string]any{"siteUrl": "", "allowNewUsers": false}); w.Code != http.StatusInternalServerError {
		t.Fatalf("got %d", w.Code)
	}
}
