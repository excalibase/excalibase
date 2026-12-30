package main

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/edgefn"
	"github.com/excalibase/provisioning-poc/internal/ratelimit"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
)

// EXC-1419: a provider sign-in is two requests, so an office of fifty needs a
// hundred; it must not stop at the 30 a minute of the credential bucket.
func TestProviderSignInDoesNotSpendTheCredentialBucket(t *testing.T) {
	instances := fakestore.NewInstances()
	platform := &fakePlatform{Orgs: fakestore.NewOrgs(), Tokens: fakestore.NewTokens()}
	deps := policyDeps(t, instances, platform, edgefn.NewFunctionStore(t.TempDir()))
	marked := func(code int) func(http.Handler) http.Handler {
		return func(http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(code) })
		}
	}
	deps.rlUnauth, deps.rlProviderSignIn = marked(http.StatusTeapot), marked(http.StatusAccepted)
	router := buildRouter(config.AppConfig{DeploymentMode: "cloud"}, platform, instances, deps)
	for _, path := range []string{"/api/auth/oauth/github/start", "/api/auth/oauth/github/callback"} {
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		if w.Code != http.StatusAccepted {
			t.Errorf("%s answered %d, want its own limit", path, w.Code)
		}
	}
}

// Fifty people start and finish a provider sign-in in the same minute, twice.
func TestProviderSignInBucketLetsAnOfficeThrough(t *testing.T) {
	handled := newProviderSignInLimiter(ratelimit.NewMemory())(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	call := func() int {
		w := httptest.NewRecorder()
		handled.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/", nil))
		return w.Code
	}
	for i := range 200 {
		if code := call(); code != http.StatusOK {
			t.Fatalf("request %d: %d", i+1, code)
		}
	}
	if code := call(); code != http.StatusTooManyRequests {
		t.Fatalf("request 201: %d, the bucket has no end", code)
	}
}
