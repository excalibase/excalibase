package main

import (
	"context"
	"net/http"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/handler"
	"github.com/excalibase/provisioning-poc/internal/service"
)

const (
	isolationStatusPath  = "/api/admin/db-isolation/"
	isolationIsolatePath = "/api/admin/db-isolation/" + matrixProjectA + "/isolate"
	isolationRestorePath = "/api/admin/db-isolation/" + matrixProjectA + "/restore"
)

func dbIsolationOn(deps *handlerDeps) {
	deps.dbIsolationHandler = handler.NewAdminDBIsolationHandler(service.NewSingleHostIsolation(), nil, features.NewStatic(features.DBIsolate))
}

func isolationRouterWithFlags(t *testing.T, flags features.Flags) (http.Handler, string) {
	t.Helper()
	router, _, admins := buildMatrixWith(t, config.AppConfig{DeploymentMode: "selfhosted"}, func(deps *handlerDeps) {
		deps.dbIsolationHandler = handler.NewAdminDBIsolationHandler(service.NewSingleHostIsolation(), nil, flags)
	})
	return router, admins[callerAdminSession]
}

func TestDBIsolation_RoutesFollowTheirFlagOnTheRealRouter(t *testing.T) {
	router, admin := isolationRouterWithFlags(t, features.NewStatic(features.DBIsolate))
	if code := matrixRequest(router, http.MethodGet, isolationStatusPath, admin); code != http.StatusOK {
		t.Errorf("%s on = %d, want 200", isolationStatusPath, code)
	}
	for _, path := range []string{isolationIsolatePath, isolationRestorePath} {
		if got := matrixAnswer(router, http.MethodPost, path, admin); got.code == http.StatusNotFound {
			t.Errorf("POST %s on is unmounted: %+v", path, got)
		}
	}
}

func TestDBIsolation_RoutesAnswerAsUnmountedWhileTheFlagIsOff(t *testing.T) {
	router, admin := isolationRouterWithFlags(t, features.NewStatic())
	for _, method := range []string{http.MethodGet, http.MethodPost} {
		want := matrixAnswer(router, method, "/api/admin/nothing-mounted-here", admin)
		for _, path := range []string{isolationStatusPath, isolationIsolatePath, isolationRestorePath} {
			if got := matrixAnswer(router, method, path, admin); got != want {
				t.Errorf("%s %s off = %+v, want the unmounted %+v", method, path, got, want)
			}
		}
	}
}

func TestDBIsolation_RoutesAreStaffSessionOnlyAndOtherwiseLookUnmounted(t *testing.T) {
	router, who, admins, _ := buildMatrixPlatform(t, config.AppConfig{DeploymentMode: "selfhosted"}, func(deps *handlerDeps, platform *fakePlatform) {
		dbIsolationOn(deps)
		withStaffRoles(deps, platform)
	})
	if code, _ := matrixBody(router, isolationStatusPath, admins[callerAdminSession]); code != http.StatusOK {
		t.Errorf("as the admin's session = %d, want 200", code)
	}
	if code := matrixRequest(router, http.MethodPost, isolationIsolatePath, ""); code != http.StatusUnauthorized {
		t.Errorf("anonymous isolate = %d, want 401", code)
	}
	tokens := map[string]string{
		callerAdminReadOnly: admins[callerAdminReadOnly], callerAdminWrite: admins[callerAdminWrite],
		callerDeveloper: who[callerDeveloper], callerOtherOrg: who[callerOtherOrg],
		callerBoundElsewhere: who[callerBoundElsewhere], callerReadOnly: who[callerReadOnly],
		callerOperator: staffSessionToken(matrixOperatorID), callerViewer: staffSessionToken(matrixViewerID),
	}
	for name, token := range tokens {
		for _, method := range []string{http.MethodGet, http.MethodPost, http.MethodPut, http.MethodDelete} {
			want := matrixAnswer(router, method, "/api/admin/zz", token)
			for _, path := range []string{isolationStatusPath, isolationIsolatePath, isolationRestorePath} {
				if got := matrixAnswer(router, method, path, token); got != want {
					t.Errorf("%s %s as %s = %+v, want the unmounted %+v", method, path, name, got, want)
				}
			}
		}
	}
}

func TestNewDBIsolationAPI_SingleHostAnswersHostOnly(t *testing.T) {
	status, err := newDBIsolationAPI(config.AppConfig{ProvisionerMode: "docker"}).Status(context.Background())
	if err != nil || status.Mode != service.DBIsolationModeHostOnly || status.Available {
		t.Fatalf("status = %+v, %v", status, err)
	}
}

func TestNewDBIsolationAPI_KubernetesWithoutEndpointsSaysSo(t *testing.T) {
	status, err := newDBIsolationAPI(config.AppConfig{ProvisionerMode: "k8s"}).Status(context.Background())
	if err != nil || status.Mode != service.DBIsolationModeCluster || status.Available || status.Reason == "" {
		t.Fatalf("status = %+v, %v", status, err)
	}
}

func TestDBIsolationDNS_NoTokenMeansNoClient(t *testing.T) {
	records, err := newDBIsolationDNS(config.AppConfig{DBEndpointDomain: "db.example.com"})
	if err != nil || records != nil {
		t.Fatalf("records = %v, %v; want none", records, err)
	}
}

func TestDBIsolationDNS_ATokenBuildsAClientScopedToTheDatabaseSuffix(t *testing.T) {
	cfg := config.AppConfig{
		DBEndpointDomain: "db.example.com",
		DBIsolation:      config.DBIsolation{DNSToken: "t", DNSZoneID: "0123456789abcdef0123456789abcdef"},
	}
	records, err := newDBIsolationDNS(cfg)
	if err != nil || records == nil {
		t.Fatalf("records = %v, %v", records, err)
	}
	if err := records.PointHost(context.Background(), "*.db.example.com", "203.0.113.20"); err == nil {
		t.Fatal("the wildcard must never be written")
	}
}

func TestDBIsolationDNS_ATokenWithoutAnEndpointDomainBuildsNothing(t *testing.T) {
	cfg := config.AppConfig{DBIsolation: config.DBIsolation{DNSToken: "t", DNSZoneID: "0123456789abcdef0123456789abcdef"}}
	if records, err := newDBIsolationDNS(cfg); err != nil || records != nil {
		t.Fatalf("records = %v, %v", records, err)
	}
}
