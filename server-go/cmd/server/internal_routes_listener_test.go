package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/edgefn"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/handler"
	"github.com/excalibase/provisioning-poc/internal/testutil"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"

	custommw "github.com/excalibase/provisioning-poc/internal/middleware"
)

const (
	listenerRuntimeSecret = "policy-runtime-secret"
	listenerSvcAuthID     = "svc-auth-listener"
	runtimeTokenHeader    = "X-Excalibase-Runtime-Token"
)

// inClusterPrefixes are the service-to-service calls whose callers (the SSH
// bastion, the S3 gateway, the auth service, a project's function runtime)
// reach provisioning on its internal listener.
var inClusterPrefixes = []string{"/internal/ssh/", "/internal/s3gateway/", "/internal/email/", "/internal/runtime/", "/internal/invoke/", "/internal/storage/"}

func arrivesInCluster(path string) bool {
	for _, prefix := range inClusterPrefixes {
		if strings.HasPrefix(path, prefix) {
			return true
		}
	}
	return false
}

// internalCall is one service-to-service request, carrying the secret its
// caller really holds: the auth service's email:send token or the project's
// runtime token.
type internalCall struct {
	method, path, body string
	header             http.Header
}

func runtimeCall(method, path, body string) internalCall {
	header := http.Header{}
	header.Set(runtimeTokenHeader, edgefn.DeriveRuntimeSecret(listenerRuntimeSecret, matrixProjectA))
	return internalCall{method: method, path: path, body: body, header: header}
}

// internalCalls covers every route the auth service and a project's function
// runtime call; both reach provisioning on its internal listener only.
func internalCalls(authToken string) []internalCall {
	project := `{"projectId":"` + matrixProjectA + `","exports":[]}`
	mail := http.Header{}
	mail.Set("Authorization", "Bearer "+authToken)
	return []internalCall{
		{method: http.MethodPost, path: "/internal/email/send", header: mail,
			body: `{"projectId":"` + matrixProjectA + `","to":"user@example.com","template":"verify_email","data":{"userEmail":"user@example.com","verifyUrl":"https://app.example.io/verify?token=abc"}}`},
		runtimeCall(http.MethodPost, "/internal/runtime/functions/x/metadata", project),
		runtimeCall(http.MethodPost, "/internal/runtime/projects/"+matrixProjectA+"/scheduler", `[]`),
		runtimeCall(http.MethodPost, "/internal/invoke/"+matrixProjectA+"/missing", `{}`),
		runtimeCall(http.MethodPost, "/internal/storage/"+matrixProjectA+"/upload-url", `{}`),
		runtimeCall(http.MethodPost, "/internal/storage/"+matrixProjectA+"/confirm-upload", `{}`),
		runtimeCall(http.MethodPost, "/internal/storage/"+matrixProjectA+"/download-url", `{}`),
		runtimeCall(http.MethodGet, "/internal/storage/"+matrixProjectA+"/metadata/s1", ""),
		runtimeCall(http.MethodDelete, "/internal/storage/"+matrixProjectA+"/s1", ""),
	}
}

func internalRoutesRouter(t *testing.T) (http.Handler, string) {
	t.Helper()
	instances := fakestore.NewInstances()
	instances.Create(&domain.DatabaseInstance{ProjectID: matrixProjectA, OrgID: matrixOrgA, Status: "ACTIVE"})
	platform := &fakePlatform{Orgs: fakestore.NewOrgs(), Tokens: fakestore.NewTokens()}
	platform.Users[listenerSvcAuthID] = &domain.User{ID: listenerSvcAuthID, Role: "platform_admin", Active: true, Kind: domain.UserKindService}
	raw := testutil.FixtureToken("svcAuthListener")
	platform.ByHash[auth.HashToken(raw)] = &domain.AccessToken{TokenHash: auth.HashToken(raw), UserID: listenerSvcAuthID, Name: "svc-auth", Permissions: chartPermissions[svcAuth]}
	functions := edgefn.NewFunctionStore(t.TempDir())
	seedPolicyFunction(t, functions)
	deps := policyDeps(t, instances, platform, functions)
	deps.storageHandler.SetRuntimeSecret(listenerRuntimeSecret)
	deps.internalEmail = handler.NewInternalEmailHandler(&countingSender{}).WithSignInMail(features.NewStatic(), relayProjects{})
	return buildRouter(config.AppConfig{DeploymentMode: "cloud"}, platform, instances, deps), raw
}

func serveInternalCall(router http.Handler, call internalCall) *httptest.ResponseRecorder {
	req := httptest.NewRequest(call.method, call.path, strings.NewReader(call.body))
	req.Header.Set("Content-Type", "application/json")
	for name, values := range call.header {
		req.Header[name] = values
	}
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	return w
}

// unmounted is how the router answers a path it does not serve.
func unmounted(router http.Handler) (int, string) {
	w := serveInternalCall(router, internalCall{method: http.MethodPost, path: "/internal/not-a-route"})
	return w.Code, w.Body.String()
}

// A leaked auth-service token or runtime secret is no use from the internet:
// the edge answers every service-to-service call as a route that does not exist.
func TestInternalServiceCalls_AreUnmountedOnTheEdge(t *testing.T) {
	router, authToken := internalRoutesRouter(t)
	wantCode, wantBody := unmounted(router)
	for _, call := range internalCalls(authToken) {
		w := serveInternalCall(router, call)
		if w.Code != wantCode || w.Body.String() != wantBody {
			t.Errorf("%s %s with its caller's secret on the edge = %d %q, want the unmounted %d", call.method, call.path, w.Code, w.Body.String(), wantCode)
		}
	}
}

func TestInternalServiceCalls_AreServedOnTheInternalListener(t *testing.T) {
	router, authToken := internalRoutesRouter(t)
	inside := custommw.MarkInternalListener(router)
	wantCode, wantBody := unmounted(router)
	for _, call := range internalCalls(authToken) {
		w := serveInternalCall(inside, call)
		if w.Code == wantCode && w.Body.String() == wantBody {
			t.Errorf("%s %s inside the cluster is unmounted, want it served", call.method, call.path)
		}
		if w.Code == http.StatusUnauthorized || w.Code == http.StatusForbidden {
			t.Errorf("%s %s inside the cluster = %d %s, want the caller's secret accepted", call.method, call.path, w.Code, w.Body.String())
		}
	}
}
