package main

import (
	"net/http"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/features"
)

const switchBackRoute = "/api/projects/" + matrixProjectA + "/apps/app-1/switch-back"

func switchBackPlatform(t *testing.T, flags features.Flags) (http.Handler, callers) {
	t.Helper()
	cfg := config.AppConfig{DeploymentMode: "selfhosted", AppHostingEnabled: true}
	router, who, _, _ := buildMatrixPlatform(t, cfg, func(deps *handlerDeps, _ *fakePlatform) { deps.features = flags })
	return router, who
}

// EXC-918: the switch back is mounted only while blue-green is on, and then needs a Developer on the project.
func TestSwitchBackRoute_IsUnmountedWhileBlueGreenIsOff(t *testing.T) {
	router, who := switchBackPlatform(t, features.NewStatic())
	code, body := suspendedRequest(router, http.MethodPost, switchBackRoute, who[callerDeveloper])
	if code != http.StatusNotFound {
		t.Fatalf("flag off: %d %s, want 404", code, body)
	}
}

func TestSwitchBackRoute_WhenOnAnswersOnlyADeveloperOfTheProject(t *testing.T) {
	router, who := switchBackPlatform(t, features.NewStatic(features.AppBlueGreen))
	for name, token := range map[string]string{
		callerAnonymous:      "",
		callerReadOnly:       who[callerReadOnly],
		callerOtherOrg:       who[callerOtherOrg],
		callerBoundElsewhere: who[callerBoundElsewhere],
	} {
		code, body := suspendedRequest(router, http.MethodPost, switchBackRoute, token)
		if code != http.StatusUnauthorized && code != http.StatusForbidden && code != http.StatusNotFound {
			t.Errorf("%s: %d %s, want a refusal", name, code, body)
		}
	}
	code, body := suspendedRequest(router, http.MethodPost, switchBackRoute, who[callerDeveloper])
	if code != http.StatusPreconditionRequired {
		t.Fatalf("developer with no If-Match: %d %s, want 428 from the handler (the route is mounted and allowed)", code, body)
	}
}
