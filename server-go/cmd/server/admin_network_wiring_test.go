package main

import (
	"context"
	"net/http"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/attackview"
	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/handler"
)

// matrixAttacks answers the attack view from nothing, like matrixAnalytics.
type matrixAttacks struct{}

func (matrixAttacks) Report(_ context.Context, window attackview.Window) (*attackview.Report, error) {
	return &attackview.Report{Mode: attackview.ModeCluster, Window: string(window), Databases: []attackview.DatabaseView{}, SharedSources: []attackview.SharedSource{}}, nil
}

const attackPath = "/api/admin/network/attacks"

func attackViewOn(deps *handlerDeps) {
	deps.adminNetworkHandler = handler.NewAdminNetworkHandler(matrixAttacks{}, features.NewStatic(features.AttackView))
}

func TestAttackView_RoutesFollowTheirFlagOnTheRealRouter(t *testing.T) {
	cases := []struct {
		name  string
		flags features.Flags
		want  int
	}{
		{"off", features.NewStatic(), http.StatusNotFound},
		{"on", features.NewStatic(features.AttackView), http.StatusOK},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			router, _, admins := buildMatrixWith(t, config.AppConfig{DeploymentMode: "selfhosted"}, func(deps *handlerDeps) {
				deps.adminNetworkHandler = handler.NewAdminNetworkHandler(matrixAttacks{}, tc.flags)
			})
			if code := matrixRequest(router, http.MethodGet, attackPath, admins[callerAdminSession]); code != tc.want {
				t.Errorf("%s with the flag %s = %d, want %d", attackPath, tc.name, code, tc.want)
			}
		})
	}
}

func TestAttackView_RouteIsStaffOnlyAndOtherwiseLooksUnmounted(t *testing.T) {
	router, who, admins := buildMatrixWith(t, config.AppConfig{DeploymentMode: "selfhosted"}, attackViewOn)
	if code, _ := matrixBody(router, attackPath, admins[callerAdminSession]); code != http.StatusOK {
		t.Errorf("as the admin's session = %d, want 200", code)
	}
	if code, _ := matrixBody(router, attackPath, ""); code != http.StatusUnauthorized {
		t.Errorf("anonymous = %d, want 401", code)
	}
	others := map[string]string{
		callerAdminReadOnly: admins[callerAdminReadOnly], callerAdminWrite: admins[callerAdminWrite],
		callerDeveloper: who[callerDeveloper], callerOtherOrg: who[callerOtherOrg],
	}
	for name, token := range others {
		wantCode, wantBody := matrixBody(router, "/api/admin/nothing-mounted-here", token)
		if code, body := matrixBody(router, attackPath, token); code != wantCode || body != wantBody {
			t.Errorf("%s = %d %q, want the unmounted %d %q", name, code, body, wantCode, wantBody)
		}
	}
}

func TestAttackView_NoMethodOrCredentialSeparatesTheRouteFromAnUnmountedOne(t *testing.T) {
	router, who, admins, _ := buildMatrixPlatform(t, config.AppConfig{DeploymentMode: "selfhosted"}, func(deps *handlerDeps, platform *fakePlatform) {
		attackViewOn(deps)
		withStaffRoles(deps, platform)
	})
	tokens := map[string]string{
		callerAdminReadOnly: admins[callerAdminReadOnly], callerAdminWrite: admins[callerAdminWrite],
		callerDeveloper: who[callerDeveloper], callerOtherOrg: who[callerOtherOrg],
		callerBoundElsewhere: who[callerBoundElsewhere], callerReadOnly: who[callerReadOnly],
		callerOperator: staffSessionToken(matrixOperatorID), callerViewer: staffSessionToken(matrixViewerID),
	}
	for name, token := range tokens {
		for _, method := range []string{http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete} {
			want := matrixAnswer(router, method, "/api/admin/zz", token)
			if got := matrixAnswer(router, method, attackPath, token); got != want {
				t.Errorf("%s %s as %s = %+v, want the unmounted %+v", method, attackPath, name, got, want)
			}
		}
	}
}
