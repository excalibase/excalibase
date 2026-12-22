package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/handler"
	custommw "github.com/excalibase/provisioning-poc/internal/middleware"
	"github.com/excalibase/provisioning-poc/internal/s3keys"
	"github.com/excalibase/provisioning-poc/internal/service"
)

func reportedBy(t *testing.T, cfg config.AppConfig) map[string]bool {
	t.Helper()
	rec := httptest.NewRecorder()
	serveConfig(cfg, features.NewStatic())(rec, httptest.NewRequest(http.MethodGet, "/api/config", nil))
	var body struct{ Features map[string]bool }
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	return body.Features
}

func s3Settings() config.AppConfig {
	return config.AppConfig{
		FileStorage: config.FileStorageConfig{AccessKeyID: "k", SecretAccessKey: "s", Endpoint: "https://store.example.test", Bucket: "b"},
		S3PublicURL: "https://s3.example.test",
	}
}

// /api/config said s3 was on whatever the install had (a retired flag reports true), so Studio offered keys with an
// empty endpoint (EXC-1075).
func TestServeConfig_S3ReportsWhatTheInstallOffers(t *testing.T) {
	if !reportedBy(t, s3Settings())["s3"] {
		t.Error("s3 reported off although storage and S3_PUBLIC_URL are set")
	}
	noAddress := s3Settings()
	noAddress.S3PublicURL = ""
	if reportedBy(t, noAddress)["s3"] {
		t.Error("s3 reported on without S3_PUBLIC_URL")
	}
	if reportedBy(t, config.AppConfig{S3PublicURL: "https://s3.example.test"})["s3"] {
		t.Error("s3 reported on without file storage")
	}
}

// Server sites were reported on while no outbound Worker was named, so Studio offered a kind the API answered with a
// plain 404 (EXC-1107).
func TestServeConfig_SitesServerFollowsTheOutboundWorker(t *testing.T) {
	sitesCfg := config.SitesConfig{AccountID: "a", APIToken: "t", DispatchNamespace: "n", BaseDomain: "excalibase.app", HostsKVNamespaceID: "k"}
	if reportedBy(t, config.AppConfig{SitesEnabled: true, Sites: sitesCfg})["sitesserver"] {
		t.Error("sitesserver reported on without an outbound Worker")
	}
	sitesCfg.OutboundWorker = "sites-outbound"
	if !reportedBy(t, config.AppConfig{SitesEnabled: true, Sites: sitesCfg})["sitesserver"] {
		t.Error("sitesserver reported off although sites and the Worker are set")
	}
	if reportedBy(t, config.AppConfig{Sites: sitesCfg})["sitesserver"] {
		t.Error("sitesserver reported on while sites are switched off")
	}
}

// Not offered, the key routes are not mounted (a nil handler); the keys that exist are still revoked with their
// project, and the gateway still asks each project's standing.
func TestWireS3Keys_OfferedMountsRoutesAndNotOfferedDoesNot(t *testing.T) {
	keys := s3keys.NewService(nil, nil, nil, nil)
	if wireS3Keys(s3Settings(), keys, nil, &service.ProvisioningService{}) == nil {
		t.Fatal("no key routes although S3 is offered")
	}
	noAddress := s3Settings()
	noAddress.S3PublicURL = ""
	if wireS3Keys(noAddress, keys, nil, &service.ProvisioningService{}) != nil {
		t.Fatal("key routes mounted without S3_PUBLIC_URL: they would issue keys with an empty endpoint")
	}
}

// With no key handler (S3 not offered) the key routes do not exist for any caller: the answer is the router's own
// 404, which MCP words as "not available on this platform". The same router with the handler reaches it.
func TestS3KeyRoutesAreAbsentWithoutTheHandler(t *testing.T) {
	probe := func(withHandler bool) int {
		cfg := config.AppConfig{DeploymentMode: "selfhosted", AppHostingEnabled: true}
		router, who, _ := buildMatrixWith(t, cfg, func(deps *handlerDeps) {
			deps.features = features.NewStatic()
			deps.storageHandler = handler.NewStorageHandler(nil, nil)
			deps.s3KeysHandler = nil
			if withHandler {
				deps.s3KeysHandler = handler.NewS3KeysHandler(policyS3Keys{}, "https://s3.example.test")
			}
		})
		req := httptest.NewRequest(http.MethodGet, "/api/projects/"+matrixProjectA+"/storage/s3-keys", nil)
		req.Header.Set("Authorization", "Bearer "+who[callerDeveloper])
		rec := httptest.NewRecorder()
		custommw.MarkInternalListener(router).ServeHTTP(rec, req)
		return rec.Code
	}
	if got := probe(false); got != http.StatusNotFound {
		t.Errorf("without the handler the key list answered %d, want 404", got)
	}
	if got := probe(true); got == http.StatusNotFound || got == http.StatusUnauthorized {
		t.Errorf("with the handler the key list answered %d, want it to reach the handler", got)
	}
}
