package appregistry

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/golang-jwt/jwt/v5"
)

type tokenResponse struct {
	Token       string `json:"token"`
	AccessToken string `json:"access_token"`
	ExpiresIn   int    `json:"expires_in"`
}

// fixedGenerations rotates nothing, unless a project is listed.
type fixedGenerations map[string]int

func (g fixedGenerations) PullGeneration(projectID string) (int, error) {
	if projectID == "proj-sealed" {
		return 0, errors.New("vault sealed")
	}
	return g[projectID], nil
}

func testInternal(t *testing.T, generations fixedGenerations) (*Internal, *Issuer) {
	t.Helper()
	issuer, _ := testIssuer(t)
	guard, err := NewInternal(service, nil)
	if err != nil {
		t.Fatal(err)
	}
	return guard.Issuing(issuer, generations), issuer
}

// unreadGenerations fails the test if the vault is read: the name check must refuse first.
type unreadGenerations struct{ t *testing.T }

func (g unreadGenerations) PullGeneration(projectID string) (int, error) {
	g.t.Errorf("the vault was read for %q", projectID)
	return 0, errors.New("must not be read")
}

func tokenHandler(t *testing.T, projects map[string]bool) (*TokenHandler, *Issuer) {
	t.Helper()
	internal, issuer := testInternal(t, fixedGenerations{"proj-rotated": 2})
	h, err := NewTokenHandler(internal, func(_ context.Context, projectID string) (bool, error) {
		if projectID == "proj-broken" {
			return false, errors.New("store down")
		}
		return projects[projectID], nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return h, issuer
}

func askToken(h http.Handler, method, user, password string, query url.Values) *httptest.ResponseRecorder {
	var req *http.Request
	if method == http.MethodPost {
		form := url.Values{"grant_type": {"password"}, "username": {user}, "password": {password}}
		for k, v := range query {
			form[k] = v
		}
		req = httptest.NewRequest(method, "/internal/registry/token", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	} else {
		req = httptest.NewRequest(method, "/internal/registry/token?"+query.Encode(), nil)
		if user != "" {
			req.SetBasicAuth(user, password)
		}
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func grantsIn(t *testing.T, issuer *Issuer, rec *httptest.ResponseRecorder) []Grant {
	t.Helper()
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	var body tokenResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || body.Token == "" || body.Token != body.AccessToken || body.ExpiresIn != int(pullTokenTTL.Seconds()) {
		t.Fatalf("body %s: %v", rec.Body, err)
	}
	var claims parsedClaims
	if _, err := jwt.ParseWithClaims(body.Token, &claims, func(*jwt.Token) (any, error) { return issuer.key.Public(), nil }); err != nil {
		t.Fatal(err)
	}
	return claims.Access
}

const service = "registry.excalibase.internal"

func TestTokenHandler_GrantsPullOnTheProjectsOwnRepositoriesOnly(t *testing.T) {
	h, issuer := tokenHandler(t, map[string]bool{"proj-a": true})
	cred := issuer.PullCredential("proj-a", 0)
	for _, method := range []string{http.MethodGet, http.MethodPost} {
		rec := askToken(h, method, cred.Username, cred.Password, url.Values{"service": {service}, "scope": {
			"repository:proj-a/api:pull,push", "repository:proj-b/api:pull", "repository:proj-a/web:pull repository:proj-ab/x:pull",
			"registry:catalog:*", "repository:proj-a/nested/x:pull", "garbage"}})
		grants := grantsIn(t, issuer, rec)
		if len(grants) != 2 || grants[0].Name != "proj-a/api" || strings.Join(grants[0].Actions, ",") != "pull" || grants[1].Name != "proj-a/web" {
			t.Errorf("%s grants %+v", method, grants)
		}
	}
}

func TestTokenHandler_RefusesWhoIsNotAProject(t *testing.T) {
	h, issuer := tokenHandler(t, map[string]bool{"proj-a": true})
	scope := url.Values{"service": {service}, "scope": {"repository:proj-a/api:pull"}}
	a := issuer.PullCredential("proj-a", 0)
	refused := map[string]struct{ user, password string }{
		"anonymous":              {"", ""},
		"a wrong password":       {"proj-a", "nope"},
		"an empty password":      {"proj-a", ""},
		"proj-a's password as b": {"proj-b", a.Password},
		"a deleted project":      {"proj-gone", issuer.PullCredential("proj-gone", 0).Password},
		"a rotated-out password": {"proj-rotated", issuer.PullCredential("proj-rotated", 1).Password},
	}
	// containerd asks by POST and others by GET, so each refusal holds for both (EXC-1386).
	for _, method := range []string{http.MethodGet, http.MethodPost} {
		for name, who := range refused {
			rec := askToken(h, method, who.user, who.password, scope)
			if rec.Code != http.StatusUnauthorized || strings.Contains(rec.Body.String(), "token") {
				t.Errorf("%s %s: %d %s", method, name, rec.Code, rec.Body)
			}
		}
	}
	issuerOnly, _ := testInternal(t, nil)
	pathGuarded, err := NewTokenHandler(issuerOnly.Issuing(issuer, unreadGenerations{t}), func(_ context.Context, projectID string) (bool, error) {
		t.Errorf("the project store was read for %q", projectID)
		return true, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, user := range []string{"../proj-a", "proj-a/../proj-b", "/", "proj-a/", "/proj-a"} {
		password := issuer.PullCredential(user, 0).Password
		for _, method := range []string{http.MethodGet, http.MethodPost} {
			if rec := askToken(pathGuarded, method, user, password, scope); rec.Code != http.StatusUnauthorized {
				t.Errorf("%s %q: %d %s", method, user, rec.Code, rec.Body)
			}
		}
	}
	for _, project := range []string{"proj-broken", "proj-sealed"} {
		for _, method := range []string{http.MethodGet, http.MethodPost} {
			if rec := askToken(h, method, project, issuer.PullCredential(project, 0).Password, scope); rec.Code != http.StatusServiceUnavailable {
				t.Errorf("%s %s: a store that cannot say is not a refusal: %d", method, project, rec.Code)
			}
		}
	}
	huge := url.Values{"service": {service}, "padding": {strings.Repeat("x", maxFormBytes)}}
	if rec := askToken(h, http.MethodPost, a.Username, a.Password, huge); rec.Code != http.StatusBadRequest {
		t.Errorf("a body over %d bytes: %d", maxFormBytes, rec.Code)
	}
	guard, _ := NewInternal(service, nil)
	if _, err := NewTokenHandler(guard, nil); err == nil {
		t.Error("a guard-only registry has no token service")
	}
	if rec := askToken(h, http.MethodGet, a.Username, a.Password, url.Values{"service": {"docker.io"}}); rec.Code != http.StatusBadRequest {
		t.Errorf("a token for another service: %d", rec.Code)
	}
	if rec := askToken(h, http.MethodDelete, a.Username, a.Password, scope); rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("delete: %d", rec.Code)
	}
	many := url.Values{"service": {service}}
	for range maxScopes + 1 {
		many.Add("scope", "repository:proj-a/api:pull")
	}
	if rec := askToken(h, http.MethodGet, a.Username, a.Password, many); rec.Code != http.StatusBadRequest {
		t.Errorf("too many scopes: %d", rec.Code)
	}
	packed := url.Values{"service": {service}, "scope": {strings.Repeat("repository:proj-a/api:pull ", maxScopes+1)}}
	if rec := askToken(h, http.MethodGet, a.Username, a.Password, packed); rec.Code != http.StatusBadRequest {
		t.Errorf("too many scopes in one field: %d", rec.Code)
	}
}
