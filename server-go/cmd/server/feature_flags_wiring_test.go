package main

import (
	"encoding/json"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/handler"
	custommw "github.com/excalibase/provisioning-poc/internal/middleware"
)

// EXC-554: what shipped dark answers exactly as a route that was never
// mounted, and answers normally once its feature is on.

// unmountedBody is what chi, and features.Require, answer for a route that is not there.
const unmountedBody = "404 page not found\n"

type darkProbe struct{ method, path string }

// darkRoutes is every route a feature hides. A declared feature with no
// probe here fails TestDarkRoutes_EveryFeatureIsWired.
var darkRoutes = map[features.Feature][]darkProbe{
	features.Credits: {
		{http.MethodGet, "/api/orgs/" + matrixOrgA + "/credits/"},
		{http.MethodGet, "/api/orgs/" + matrixOrgA + "/credits/entries"},
		{http.MethodGet, "/api/orgs/" + matrixOrgA + "/credits/statement"},
		{http.MethodPost, "/api/credits/terms"},
		{http.MethodPost, "/api/admin/console/orgs/" + matrixOrgA + "/credits"},
		{http.MethodPost, "/api/admin/console/credits/bulk-grants/preview"},
		{http.MethodPost, "/api/admin/console/credits/bulk-grants"},
		{http.MethodGet, "/api/admin/console/credits/bulk-grants"},
	},
	features.PlanBudget: {
		{http.MethodGet, "/api/orgs/" + matrixOrgA + "/plan-budget"},
	},

	features.Workflows: {
		{http.MethodGet, "/api/projects/" + matrixProjectA + "/workflows/"},
		{http.MethodPost, "/api/projects/" + matrixProjectA + "/workflows/"},
		{http.MethodPost, "/api/projects/" + matrixProjectA + "/workflows/validate"},
		{http.MethodGet, "/api/projects/" + matrixProjectA + "/workflow-executions/"},
		{http.MethodGet, "/api/projects/" + matrixProjectA + "/workflow-executions/wfx_1/logs"},
	},
	features.SSHBastion: {
		{http.MethodGet, "/api/auth/ssh-keys/"},
		{http.MethodPost, "/api/auth/ssh-keys/"},
		{http.MethodPost, "/api/auth/ssh-keys/challenge"},
		{http.MethodPost, "/api/auth/ssh-keys/confirm"},
		{http.MethodDelete, "/api/auth/ssh-keys/sshk_0123456789abcdef0123456789abcdef"},
		{http.MethodGet, "/api/projects/" + matrixProjectA + "/ssh-tunnel/"},
		{http.MethodPut, "/api/projects/" + matrixProjectA + "/ssh-tunnel/"},
		{http.MethodPost, "/internal/ssh/authorize"},
		{http.MethodPost, "/internal/ssh/recheck"},
		{http.MethodPost, "/internal/ssh/report"},
		{http.MethodGet, "/internal/ssh/events"},
		{http.MethodGet, "/internal/ssh/keys"},
	},
	// Off too, new DocumentDB projects are not set up and no document watcher starts (internal/service).
	// Off too, no login or record is made and the vault answers as before (internal/service, internal/handler).
}

func darkFeatureRouter(t *testing.T, on ...features.Feature) (http.Handler, string) {
	t.Helper()
	mode := "selfhosted"
	if slices.Contains(on, features.PlanBudget) {
		mode = "cloud" // the plan budget applies only on the cloud
	}
	return darkFeatureRouterIn(t, mode, on...)
}

func darkFeatureRouterIn(t *testing.T, mode string, on ...features.Feature) (http.Handler, string) {
	t.Helper()
	cfg := config.AppConfig{DeploymentMode: mode, AppHostingEnabled: true}
	router, who, _ := buildMatrixWith(t, cfg, func(deps *handlerDeps) {
		deps.features = features.NewStatic(on...)
		// Storage mounts only when the object store is configured.
		deps.storageHandler = handler.NewStorageHandler(nil, nil)
		deps.fnHandler = handler.NewFunctionHandler(nil, nil, nil, nil, nil, "")
		deps.s3KeysHandler = handler.NewS3KeysHandler(policyS3Keys{}, "")
		deps.s3GatewayHandler = handler.NewS3GatewayHandler(policyGatewayKeys{}, policyGatewayStorage{})
	})
	return router, who[callerDeveloper]
}

func probeDark(router http.Handler, probe darkProbe, token string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(probe.method, probe.path, strings.NewReader("{}"))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	// Probed on the internal listener, where every route is mounted.
	custommw.MarkInternalListener(router).ServeHTTP(w, req)
	return w
}

// darkWork is every feature that gates background work or response fields,
// not a route; its test proves nothing changes while it is off.
var darkWork = map[features.Feature]string{
	// Off, a single host keeps answering that it builds nothing (ModeSingleHost).
	// Off, a new personal token stays a legacy bearer token (internal/handler).
	// Off, a service account key is an unknown key and no service account table is read (cmd/server).
	// Off, the policy gate is next: every answer is as before and nothing is read (cmd/server).
	// Only compares and reports: off, no database row is read for the comparison (internal/projectshadow).
	// Off, no container route is mounted and the access gate gets no container store (cmd/server).
	// Only MCP's invoke_function reads it; no route is gated (internal/mcpserver).
	// Off, rotation leaves sessions alone, credentials carry no reader and the
	// read address names the owner (internal/service).
	// Off, a copies request is refused and the plan's count stands (internal/service); the route is gated in main.go.
	// Off, apps deploy by tag and are pulled always (internal/service, internal/k8s).
	// Off, a suspension sends no mail (internal/adminconsole).
	features.SuspensionEmails: "TestSuspendSendsNothingWhileTheFlagIsOff",
	// Off, no retry sweep, no extra alert and the old "retry to continue" text (cmd/server, internal/service).
	// Off, nothing is read from the kubelet or the engine and nothing is stored (cmd/server).
	// Off, every account resolves as full and the trust tables are never read; no route is gated yet (internal/trust).
	features.LimitedTrial: "TestFlagOffEveryoneIsFullAndNothingIsRead",
	// Off, nothing is evaluated or stored (cmd/server).
	// Admin-only routes: probed with an admin session, which this harness does not carry (cmd/server).
	// Admin-only route: probed with an admin session (cmd/server).
	// Admin-only routes: probed with an admin session (cmd/server).
	// No route: the detector starts only with both flags on, on Kubernetes (EXC-923).
	// No route: off, Services, the endpoint response and Studio are as before (internal/service, internal/handler).
	// Off, no budget is read and no growth step is checked (internal/storage/postgres, internal/planbudget).
	features.PlanBudget: "TestAdmissionIsOffWhileTheFlagIsOff",
	features.CreditBurn: "TestMeteringRunsOnlyOnACloudInstallWithTheFlagOn",
	// Off, no app is rendered with a bandwidth cap or a WebSocket refusal (internal/freelimits).
	features.FreeLimits: "TestFlagOffNoAppIsLimited",
	// Decides after the answer has gone and changes nothing: off, no request is queued or checked (internal/iam/shadow).
	// A flag with no route of its own: it decides whether a container may hold a second database (EXC-946).
	// No route: off, nothing is built and no disk lease is taken (cmd/server).
	// No route: off, a removal takes no dump and writes no record (internal/service).
	// The tunnel connector template answers as an unknown id while it is off (internal/service).
	// No route: off, a removal dumps nothing and purges the files as before (internal/service, EXC-944).
}

func TestDarkRoutes_EveryFeatureIsWired(t *testing.T) {
	for _, feature := range features.All() {
		if len(darkRoutes[feature]) == 0 && darkWork[feature] == "" {
			t.Errorf("feature %s hides no route this test probes", feature)
		}
	}
}

func TestDarkRoutes_AnswerAsUnmountedWhenOff(t *testing.T) {
	router, token := darkFeatureRouter(t)
	for feature, probes := range darkRoutes {
		for _, probe := range probes {
			w := probeDark(router, probe, token)
			if w.Code != http.StatusNotFound || w.Body.String() != unmountedBody {
				t.Errorf("%s off: %s %s answered %d %q", feature, probe.method, probe.path, w.Code, w.Body.String())
			}
		}
	}
}

func TestDarkRoutes_AreServedWhenOn(t *testing.T) {
	for feature, probes := range darkRoutes {
		router, token := darkFeatureRouter(t, feature)
		for _, probe := range probes {
			if w := probeDark(router, probe, token); w.Body.String() == unmountedBody {
				t.Errorf("%s on: %s %s is still unmounted", feature, probe.method, probe.path)
			}
		}
	}
}

// One feature's switch never lights another's routes.
func TestDarkRoutes_FollowOnlyTheirOwnFeature(t *testing.T) {
	for feature, probes := range darkRoutes {
		for _, other := range features.All() {
			if other == feature {
				continue
			}
			router, token := darkFeatureRouter(t, other)
			for _, probe := range probes {
				if w := probeDark(router, probe, token); w.Body.String() != unmountedBody {
					t.Errorf("only %s on: %s %s answered %d", other, probe.method, probe.path, w.Code)
				}
			}
		}
	}
}

func TestConfig_ReportsEveryFeature(t *testing.T) {
	for _, on := range [][]features.Feature{nil, {}, features.All()} {
		router, token := darkFeatureRouter(t, on...)
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/api/config", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		router.ServeHTTP(w, req)
		var body struct {
			Features map[string]bool `json:"features"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
			t.Fatalf("decode /api/config: %v", err)
		}
		mode := "selfhosted"
		if slices.Contains(on, features.PlanBudget) {
			mode = "cloud"
		}
		want := reportedFeatures(config.AppConfig{DeploymentMode: mode, AppHostingEnabled: true}, features.Snapshot(t.Context(), features.NewStatic(on...)))
		if len(body.Features) != len(want) {
			t.Fatalf("on %v: /api/config features %v, want %v", on, body.Features, want)
		}
		for name, enabled := range want {
			if body.Features[name] != enabled {
				t.Errorf("on %v: /api/config says %s=%v", on, name, body.Features[name])
			}
		}
	}
}

// EXC-662: the redirect list is an Admin's to write.
func TestAuthSettingsWritesNeedAnAdmin(t *testing.T) {
	put := darkProbe{http.MethodPut, "/api/projects/" + matrixProjectA + "/auth-settings"}
	for _, on := range [][]features.Feature{{}, {}} {
		router, developer := darkFeatureRouter(t, on...)
		if w := probeDark(router, put, developer); w.Code != http.StatusForbidden {
			t.Errorf("%v on: a Developer's write answered %d", on, w.Code)
		}
	}
}

// The budget route shows a budget only where one is enforced: the flag on and the cloud.
func TestThePlanBudgetRouteNeedsTheCloudAsWellAsTheFlag(t *testing.T) {
	probe := darkProbe{method: http.MethodGet, path: "/api/orgs/" + matrixOrgA + "/plan-budget"}
	for _, c := range []struct {
		name    string
		mode    string
		on      []features.Feature
		mounted bool
	}{
		{"cloud, flag on", "cloud", []features.Feature{features.PlanBudget}, true},
		{"cloud, flag off", "cloud", nil, false},
		{"self-hosted, flag on", "selfhosted", []features.Feature{features.PlanBudget}, false},
	} {
		router, token := darkFeatureRouterIn(t, c.mode, c.on...)
		w := probeDark(router, probe, token)
		if (w.Code == http.StatusNotFound && w.Body.String() == unmountedBody) == c.mounted {
			t.Errorf("%s: answered %d %q, mounted should be %v", c.name, w.Code, w.Body.String(), c.mounted)
		}
	}
}

// Every named piece of work must be a test that exists: a typo would pass the check above and prove nothing.
func TestDarkWork_NamesATestThatExists(t *testing.T) {
	sources := map[string]string{}
	err := filepath.WalkDir("../..", func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() || !strings.HasSuffix(path, "_test.go") {
			return err
		}
		body, readErr := os.ReadFile(path)
		sources[path] = string(body)
		return readErr
	})
	if err != nil {
		t.Fatal(err)
	}
	for feature, name := range darkWork {
		found := false
		for _, body := range sources {
			if strings.Contains(body, "func "+name+"(") {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("feature %s names %s, which is no test in the module", feature, name)
		}
	}
}
