package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/handler"
	"github.com/excalibase/provisioning-poc/internal/testutil"

	custommw "github.com/excalibase/provisioning-poc/internal/middleware"
)

const s3GatewayAuthorizePath = "/internal/s3gateway/authorize"

func s3GatewayRouter(t *testing.T) (http.Handler, string) {
	t.Helper()
	cfg := config.AppConfig{DeploymentMode: "selfhosted"}
	router, _, _, platform := buildMatrixPlatform(t, cfg, func(deps *handlerDeps, _ *fakePlatform) {
		deps.features = features.NewStatic(features.S3)
		deps.s3GatewayHandler = handler.NewS3GatewayHandler(policyGatewayKeys{}, policyGatewayStorage{})
	})
	platform.Users[bastionServiceUserID] = &domain.User{ID: bastionServiceUserID, Role: "platform_admin", Active: true, Kind: domain.UserKindService}
	raw := testutil.FixtureToken("svcS3Gateway")
	platform.ByHash[auth.HashToken(raw)] = &domain.AccessToken{TokenHash: auth.HashToken(raw), UserID: bastionServiceUserID, Name: "svc-s3gateway", Permissions: []string{"s3gateway:serve"}}
	return router, raw
}

// callGateway posts to the authorize call; the stub keys deny every access
// key, so a call that reached the handler is the handler's own S3 refusal.
func callGateway(router http.Handler, token string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, s3GatewayAuthorizePath, strings.NewReader(`{}`))
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	return w
}

// A leaked gateway token is no use from the internet: the edge answers the
// gateway's calls as routes that do not exist.
func TestS3GatewayCalls_AreUnmountedOnTheEdge(t *testing.T) {
	router, token := s3GatewayRouter(t)
	if w := callGateway(router, token); w.Code != http.StatusNotFound {
		t.Errorf("the gateway token on the edge = %d %s, want 404", w.Code, w.Body.String())
	}
}

func TestS3GatewayCalls_AreServedOnTheInternalListener(t *testing.T) {
	router, token := s3GatewayRouter(t)
	inside := custommw.MarkInternalListener(router)
	served := callGateway(inside, token)
	if !strings.Contains(served.Body.String(), "AccessDenied") && !strings.Contains(served.Body.String(), "InvalidAccessKeyId") && !strings.Contains(served.Body.String(), "SignatureDoesNotMatch") {
		t.Errorf("the gateway token inside the cluster = %d %s, want the handler's own answer", served.Code, served.Body.String())
	}
	if w := callGateway(inside, ""); w.Code != http.StatusUnauthorized {
		t.Errorf("no token inside the cluster = %d, want 401", w.Code)
	}
}
