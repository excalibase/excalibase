package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/handler"
	custommw "github.com/excalibase/provisioning-poc/internal/middleware"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/sshtunnel"
	"github.com/excalibase/provisioning-poc/internal/testutil"
)

// matrixBastion answers every call with nothing to do, so a request that gets
// past the gates is a 200 and one that does not is the gate's refusal.
type matrixBastion struct{}

func (matrixBastion) Open(context.Context, service.SSHAuthorizeRequest) sshtunnel.Opened {
	return sshtunnel.Opened{SSHDecision: domain.SSHDecision{Reason: domain.SSHDenyForbidden}}
}
func (matrixBastion) Recheck(context.Context, []string) ([]string, error)  { return nil, nil }
func (matrixBastion) Report(context.Context, sshtunnel.Report) (int, error) { return 0, nil }

// bastionPermissions is what the bastion's service principal is minted with.
// It holds no PermManageUsers-backed route and nothing outside its own calls.
var bastionPermissions = []string{"sshbastion:authorize", "sshbastion:recheck", "sshbastion:report"}

const (
	bastionCaller        = "svcSSHBastion"
	bastionRecheckOnly   = "svcSSHBastionRecheckOnly"
	bastionServiceUserID = "svc-ssh-bastion-1"
)

var bastionCalls = []string{handler.SSHBastionAuthorizePath, handler.SSHBastionRecheckPath, handler.SSHBastionReportPath}

func bastionRouter(t *testing.T, on bool) (http.Handler, callers) {
	t.Helper()
	cfg := config.AppConfig{DeploymentMode: "selfhosted"}
	router, who, admins, platform := buildMatrixPlatform(t, cfg, func(deps *handlerDeps, _ *fakePlatform) {
		if !on {
			deps.features = features.NewStatic()
		}
	})
	platform.Users[bastionServiceUserID] = &domain.User{ID: bastionServiceUserID, Role: "platform_admin", Active: true, Kind: domain.UserKindService}
	issue := func(name string, perms []string) {
		raw := testutil.FixtureToken(name)
		platform.ByHash[auth.HashToken(raw)] = &domain.AccessToken{TokenHash: auth.HashToken(raw), UserID: bastionServiceUserID, Name: "svc-ssh-bastion", Permissions: perms}
		who[name] = raw
	}
	issue(bastionCaller, bastionPermissions)
	issue(bastionRecheckOnly, []string{"sshbastion:recheck"})
	issue("svcS3", []string{"s3gateway:serve"})
	who[callerAdminSession] = admins[callerAdminSession]
	who[callerAdminWrite] = admins[callerAdminWrite]
	return router, who
}

func postBastion(router http.Handler, path, token string, internal bool) int {
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{}`))
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	w := httptest.NewRecorder()
	if internal {
		custommw.MarkInternalListener(router).ServeHTTP(w, req)
	} else {
		router.ServeHTTP(w, req)
	}
	return w.Code
}

func TestSSHBastionCalls_ReachOnlyTheBastionTokenOnTheInternalListener(t *testing.T) {
	router, who := bastionRouter(t, true)
	for _, path := range bastionCalls {
		if code := postBastion(router, path, who[bastionCaller], true); code != http.StatusOK {
			t.Errorf("bastion %s = %d", path, code)
		}
		for caller, want := range map[string]int{
			callerAnonymous:    http.StatusUnauthorized,
			callerDeveloper:    http.StatusForbidden,
			callerAdminSession: http.StatusForbidden,
			callerAdminWrite:   http.StatusForbidden,
			"svcS3":            http.StatusForbidden,
		} {
			if code := postBastion(router, path, who[caller], true); code != want {
				t.Errorf("%s %s = %d, want %d", caller, path, code, want)
			}
		}
		// Through the edge, the calls do not exist.
		if code := postBastion(router, path, who[bastionCaller], false); code != http.StatusNotFound {
			t.Errorf("bastion %s on the public listener = %d", path, code)
		}
	}
	if code := postBastion(router, handler.SSHBastionAuthorizePath, who[bastionRecheckOnly], true); code != http.StatusForbidden {
		t.Errorf("a recheck-only token opened a tunnel: %d", code)
	}
	if code := postBastion(router, handler.SSHBastionRecheckPath, who[bastionRecheckOnly], true); code != http.StatusOK {
		t.Errorf("a recheck-only token was refused its own call: %d", code)
	}
}

func TestSSHBastionCalls_AreUnmountedWhileTheFlagIsOff(t *testing.T) {
	router, who := bastionRouter(t, false)
	for _, path := range bastionCalls {
		if code := postBastion(router, path, who[bastionCaller], true); code != http.StatusNotFound {
			t.Errorf("%s with the flag off = %d", path, code)
		}
	}
}

// The bastion's principal must never be a platform-admin override: its token
// lists only its own calls, so the capability gate bounds it to them.
func TestSSHBastionPermissionsNameOnlyItsOwnCalls(t *testing.T) {
	for _, perm := range bastionPermissions {
		capability, err := auth.ParseCapability(perm)
		if err != nil || capability.Resource != "sshbastion" || capability.Selector != "" {
			t.Errorf("%s: %+v %v", perm, capability, err)
		}
	}
}
