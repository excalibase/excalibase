package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/edgefn"
	custommw "github.com/excalibase/provisioning-poc/internal/middleware"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
)

// EXC-1419: sign-in is not held to a number of requests per address, so an office
// behind one address gets in. The handler counts its wrong passwords instead.
func TestSignInDoesNotSpendTheCredentialBucket(t *testing.T) {
	instances := fakestore.NewInstances()
	platform := &fakePlatform{Orgs: fakestore.NewOrgs(), Tokens: fakestore.NewTokens()}
	deps := policyDeps(t, instances, platform, edgefn.NewFunctionStore(t.TempDir()))
	deps.rlUnauth = custommw.RateLimit(custommw.PerIP, 1, time.Minute)
	router := buildRouter(config.AppConfig{DeploymentMode: "cloud"}, platform, instances, deps)
	for i := range 40 {
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/auth/login",
			strings.NewReader(fmt.Sprintf(`{"username":"nobody%d@example.test","password":"x"}`, i))))
		if w.Code == http.StatusTooManyRequests {
			t.Fatalf("sign-in %d answered 429", i+1)
		}
	}
}
