package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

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
func (matrixBastion) Recheck(context.Context, []string) ([]string, error)   { return nil, nil }
func (matrixBastion) Report(context.Context, sshtunnel.Report) (int, error) { return 0, nil }

// bastionPermissions is what the bastion's service principal is minted with.
// It holds no PermManageUsers-backed route and nothing outside its own calls.
var bastionPermissions = []string{"sshbastion:authorize", "sshbastion:recheck", "sshbastion:report", "sshbastion:keys:read", "sshbastion:denylist:read"}

const (
	bastionCaller        = "svcSSHBastion"
	bastionRecheckOnly   = "svcSSHBastionRecheckOnly"
	bastionServiceUserID = "svc-ssh-bastion-1"
)

var bastionCalls = []string{handler.SSHBastionAuthorizePath, handler.SSHBastionRecheckPath, handler.SSHBastionReportPath}

// matrixEvents answers the long-poll with nothing to close.
type matrixEvents struct{}

func (matrixEvents) Wait(context.Context, string, time.Duration) (sshtunnel.Batch, error) {
	return sshtunnel.Batch{Cursor: "100"}, nil
}

func bastionRouter(t *testing.T, on bool) (http.Handler, callers) {
	t.Helper()
	cfg := config.AppConfig{DeploymentMode: "selfhosted"}
	router, who, admins, platform := buildMatrixPlatform(t, cfg, func(deps *handlerDeps, _ *fakePlatform) {
		if !on {
			deps.features = features.NewStatic()
		}
	})
	platform.Users[bastionServiceUserID] = &domain.User{ID: bastionServiceUserID, Username: domain.SSHBastionPrincipal, Role: "platform_admin", Active: true, Kind: domain.UserKindService}
	issue := func(name string, perms []string) {
		raw := testutil.FixtureToken(name)
		platform.ByHash[auth.HashToken(raw)] = &domain.AccessToken{TokenHash: auth.HashToken(raw), UserID: bastionServiceUserID, Name: "svc-ssh-bastion", Permissions: perms}
		who[name] = raw
	}
	issue(bastionCaller, bastionPermissions)
	issue(bastionRecheckOnly, []string{"sshbastion:recheck"})
	issue("svcS3", []string{"s3gateway:serve"})
	issue(bastionCallsOnly, []string{"sshbastion:authorize", "sshbastion:recheck", "sshbastion:report"})
	issue(bastionKeyReader, []string{"sshbastion:keys:read"})
	issue(bastionDenyReader, []string{"sshbastion:denylist:read"})
	who[callerAdminSession] = admins[callerAdminSession]
	who[callerAdminWrite] = admins[callerAdminWrite]
	return router, who
}

// postBastion calls from inside the cluster, where the bastion runs.
func postBastion(router http.Handler, path, token string) int {
	return postBastionVia(custommw.MarkInternalListener(router), path, token)
}

func postBastionVia(router http.Handler, path, token string) int {
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{}`))
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	return w.Code
}

func TestSSHBastionCalls_ReachOnlyTheBastionToken(t *testing.T) {
	router, who := bastionRouter(t, true)
	for _, path := range bastionCalls {
		if code := postBastion(router, path, who[bastionCaller]); code != http.StatusOK {
			t.Errorf("bastion %s = %d", path, code)
		}
		for caller, want := range map[string]int{
			callerAnonymous:    http.StatusUnauthorized,
			callerDeveloper:    http.StatusForbidden,
			callerAdminSession: http.StatusForbidden,
			callerAdminWrite:   http.StatusForbidden,
			"svcS3":            http.StatusForbidden,
		} {
			if code := postBastion(router, path, who[caller]); code != want {
				t.Errorf("%s %s = %d, want %d", caller, path, code, want)
			}
		}
	}
	if code := postBastion(router, handler.SSHBastionAuthorizePath, who[bastionRecheckOnly]); code != http.StatusForbidden {
		t.Errorf("a recheck-only token opened a tunnel: %d", code)
	}
	if code := postBastion(router, handler.SSHBastionRecheckPath, who[bastionRecheckOnly]); code != http.StatusOK {
		t.Errorf("a recheck-only token was refused its own call: %d", code)
	}
}

// A leaked bastion token is no use from the internet: the edge answers the
// bastion's calls as routes that do not exist.
func TestSSHBastionCalls_AreUnmountedOnTheEdge(t *testing.T) {
	router, who := bastionRouter(t, true)
	for _, path := range bastionCalls {
		if code := postBastionVia(router, path, who[bastionCaller]); code != http.StatusNotFound {
			t.Errorf("the bastion token on the edge %s = %d, want 404", path, code)
		}
	}
}

func TestSSHBastionCalls_AreUnmountedWhileTheFlagIsOff(t *testing.T) {
	router, who := bastionRouter(t, false)
	for _, path := range bastionCalls {
		if code := postBastion(router, path, who[bastionCaller]); code != http.StatusNotFound {
			t.Errorf("%s with the flag off = %d", path, code)
		}
	}
}

// The bastion's principal must never be a platform-admin override: its token
// lists only its own calls, so the capability gate bounds it to them.
func TestSSHBastionPermissionsNameOnlyItsOwnCalls(t *testing.T) {
	for _, perm := range bastionPermissions {
		capability, err := auth.ParseCapability(perm)
		pull := capability.String() == "sshbastion:keys:read" || capability.String() == "sshbastion:denylist:read"
		if err != nil || capability.Resource != "sshbastion" || (capability.Selector != "" && !pull) {
			t.Errorf("%s: %+v %v", perm, capability, err)
		}
	}
}

func getBastionEvents(router http.Handler, token string) int {
	req := httptest.NewRequest(http.MethodGet, handler.SSHBastionEventsPath+"?wait=0", nil)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	return w.Code
}

// The long-poll is the recheck capability's: the bastion's recheck token reads it, a token that
// can only open or report cannot, and neither can any user.
func TestSSHBastionEvents_ReachOnlyTheRecheckToken(t *testing.T) {
	router, who := bastionRouter(t, true)
	inside := custommw.MarkInternalListener(router)
	for caller, want := range map[string]int{
		bastionCaller:      http.StatusOK,
		bastionRecheckOnly: http.StatusOK,
		callerAnonymous:    http.StatusUnauthorized,
		callerDeveloper:    http.StatusForbidden,
		callerAdminSession: http.StatusForbidden,
		callerAdminWrite:   http.StatusForbidden,
		"svcS3":            http.StatusForbidden,
	} {
		if code := getBastionEvents(inside, who[caller]); code != want {
			t.Errorf("%s = %d, want %d", caller, code, want)
		}
	}
	if code := getBastionEvents(router, who[bastionCaller]); code != http.StatusNotFound {
		t.Errorf("the bastion token on the edge = %d, want 404", code)
	}
	off, offWho := bastionRouter(t, false)
	if code := getBastionEvents(custommw.MarkInternalListener(off), offWho[bastionCaller]); code != http.StatusNotFound {
		t.Errorf("with the flag off = %d, want 404", code)
	}
}
