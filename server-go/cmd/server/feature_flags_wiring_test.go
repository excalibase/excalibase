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
	features.AppGitBuilds: {
		{http.MethodPost, "/api/projects/" + matrixProjectA + "/internal-registry/pull-credential/rotate"},
		{http.MethodGet, "/api/projects/" + matrixProjectA + "/apps/app-1/git"},
		{http.MethodPut, "/api/projects/" + matrixProjectA + "/apps/app-1/git"},
		{http.MethodPost, "/api/projects/" + matrixProjectA + "/apps/app-1/git/sign-in"},
		{http.MethodGet, "/api/projects/" + matrixProjectA + "/apps/app-1/git/repositories"},
		{http.MethodGet, "/api/projects/" + matrixProjectA + "/apps/app-1/builds"},
		{http.MethodPost, "/api/projects/" + matrixProjectA + "/apps/app-1/builds"},
		{http.MethodGet, "/api/projects/" + matrixProjectA + "/apps/app-1/builds/b-1"},
	},
	features.Credits: {
		{http.MethodGet, "/api/orgs/" + matrixOrgA + "/credits/"},
		{http.MethodGet, "/api/orgs/" + matrixOrgA + "/credits/entries"},
		{http.MethodGet, "/api/orgs/" + matrixOrgA + "/credits/statement"},
		{http.MethodPost, "/api/credits/terms"},
		{http.MethodPost, "/api/admin/console/orgs/" + matrixOrgA + "/credits"},
	},
	features.PlanBudget: {
		{http.MethodGet, "/api/orgs/" + matrixOrgA + "/plan-budget"},
	},
	features.ReadReplicas: {
		{http.MethodGet, "/api/provision/" + matrixProjectA + "/replicas/"},
		{http.MethodPost, "/api/provision/" + matrixProjectA + "/replicas/"},
		{http.MethodPost, "/api/provision/" + matrixProjectA + "/replicas/proj-rep00001/promote"},
	},
	features.MCP: {
		{http.MethodPost, "/mcp"},
		{http.MethodGet, "/api/schema/" + matrixProjectA + "/query?sql=select+1"},
		{http.MethodGet, "/api/projects/" + matrixProjectA + "/ai-activity/"},
	},
	features.Pipeline: {
		{http.MethodGet, "/api/projects/" + matrixProjectA + "/apps/app-1/deploys/dep-1"},
	},
	features.MySQL: {
		{http.MethodGet, "/api/mysql/catalog"},
	},

	features.SlowQueries: {
		{http.MethodGet, "/api/provision/" + matrixProjectA + "/slow-queries/"},
		{http.MethodPost, "/api/provision/" + matrixProjectA + "/slow-queries/reset"},
		{http.MethodPost, "/api/provision/" + matrixProjectA + "/slow-queries/enable"},
	},
	features.Backfill: {
		{http.MethodGet, "/api/schema/" + matrixProjectA + "/backfills"},
		{http.MethodGet, "/api/schema/" + matrixProjectA + "/backfills/bf-1"},
		{http.MethodPost, "/api/schema/" + matrixProjectA + "/backfills"},
		{http.MethodPost, "/api/schema/" + matrixProjectA + "/backfills/bf-1/stop"},
		{http.MethodPost, "/api/schema/" + matrixProjectA + "/backfills/bf-1/continue"},
	},
	features.RequestMetrics: {
		{http.MethodGet, "/api/provision/" + matrixProjectA + "/requests?range=1h"},
	},
	features.Advisors: {
		{http.MethodGet, "/api/provision/" + matrixProjectA + "/advisors"},
	},
	features.MetricsEndpoint: {
		{http.MethodGet, "/api/projects/" + matrixProjectA + "/metrics"},
		{http.MethodGet, "/api/projects/" + matrixProjectA + "/metrics-keys"},
		{http.MethodPost, "/api/projects/" + matrixProjectA + "/metrics-keys"},
		{http.MethodDelete, "/api/projects/" + matrixProjectA + "/metrics-keys/key-1"},
	},
	features.LogDrains: {
		{http.MethodGet, "/api/projects/" + matrixProjectA + "/log-drains"},
		{http.MethodPost, "/api/projects/" + matrixProjectA + "/log-drains"},
		{http.MethodPatch, "/api/projects/" + matrixProjectA + "/log-drains/ld_1"},
		{http.MethodDelete, "/api/projects/" + matrixProjectA + "/log-drains/ld_1"},
		{http.MethodPost, "/internal/log-forwarder/pull"},
		{http.MethodPost, "/internal/log-forwarder/ack"},
	},
	features.AuthOAuth: {
		{http.MethodGet, "/api/projects/" + matrixProjectA + "/auth-providers"},
		{http.MethodPut, "/api/projects/" + matrixProjectA + "/auth-providers/github"},
	},
	features.DBReadAddress: {
		{http.MethodGet, "/api/projects/" + matrixProjectA + "/db-read-address/"},
		{http.MethodPut, "/api/projects/" + matrixProjectA + "/db-read-address/"},
	},
	features.AuthGuest: {
		{http.MethodPut, "/api/projects/" + matrixProjectA + "/auth-settings/guest-captcha"},
		{http.MethodDelete, "/api/projects/" + matrixProjectA + "/auth-settings/guest-captcha"},
	},
	features.AuthHooks: {
		{http.MethodGet, "/api/projects/" + matrixProjectA + "/auth-hooks"},
		{http.MethodPut, "/api/projects/" + matrixProjectA + "/auth-hooks/send_email"},
		{http.MethodPost, "/api/projects/" + matrixProjectA + "/auth-hooks/secret"},
		{http.MethodDelete, "/api/projects/" + matrixProjectA + "/auth-hooks/secret"},
	},
	features.AuthMFA: {
		{http.MethodPut, "/api/projects/" + matrixProjectA + "/auth-settings/mfa"},
		{http.MethodDelete, "/api/projects/" + matrixProjectA + "/end-users/7/factors"},
	},
	features.DBAllowList: {
		{http.MethodGet, "/api/projects/" + matrixProjectA + "/db-endpoint/allowed-sources"},
		{http.MethodPut, "/api/projects/" + matrixProjectA + "/db-endpoint/allowed-sources"},
	},
	features.SSHBastion: {
		{http.MethodGet, "/api/auth/ssh-keys/"},
		{http.MethodPost, "/api/auth/ssh-keys/"},
		{http.MethodPost, "/api/auth/ssh-keys/challenge"},
		{http.MethodPost, "/api/auth/ssh-keys/confirm"},
		{http.MethodDelete, "/api/auth/ssh-keys/sshk_0123456789abcdef0123456789abcdef"},
		{http.MethodGet, "/api/projects/" + matrixProjectA + "/ssh-tunnel/"},
		{http.MethodPut, "/api/projects/" + matrixProjectA + "/ssh-tunnel/"},
	},
	features.QueryActivity: {
		{http.MethodGet, "/api/provision/" + matrixProjectA + "/activity/"},
		{http.MethodPost, "/api/provision/" + matrixProjectA + "/activity/cancel"},
		{http.MethodPost, "/api/schema/" + matrixProjectA + "/explain"},
	},
	features.DBGuard: {
		{http.MethodGet, "/api/projects/" + matrixProjectA + "/db-endpoint/bans"},
		{http.MethodPost, "/api/projects/" + matrixProjectA + "/db-endpoint/bans"},
		{http.MethodDelete, "/api/projects/" + matrixProjectA + "/db-endpoint/bans"},
	},
	features.AuthUser: {
		{http.MethodGet, "/api/projects/" + matrixProjectA + "/end-users/7"},
		{http.MethodPatch, "/api/projects/" + matrixProjectA + "/end-users/7"},
		{http.MethodDelete, "/api/projects/" + matrixProjectA + "/end-users/7"},
	},
	features.HostMetrics: {
		{http.MethodGet, "/api/admin/monitoring/host"},
		{http.MethodPut, "/api/admin/monitoring/alert-settings"},
		{http.MethodPost, "/api/admin/monitoring/alert-settings/test"},
		{http.MethodGet, "/api/projects/" + matrixProjectA + "/containers/metrics"},
	},
	features.DBCopy: {
		{http.MethodPost, "/api/provision/" + matrixProjectA + "/backup/copy"},
	},
	// Off too, new DocumentDB projects are not set up and no document watcher starts (internal/service).
	features.DocumentDBRealtime: {
		{http.MethodPost, "/api/provision/" + matrixProjectA + "/documentdb/realtime"},
	},
	// Off too, no login or record is made and the vault answers as before (internal/service, internal/handler).
	features.DocumentDBEngine: {
		{http.MethodGet, "/api/provision/" + matrixProjectA + "/documentdb/collections/"},
		{http.MethodPut, "/api/provision/" + matrixProjectA + "/documentdb/collections/"},
	},
	features.MajorUpgrade: {
		{http.MethodGet, "/api/provision/" + matrixProjectA + "/major-upgrade"},
		{http.MethodPost, "/api/provision/" + matrixProjectA + "/major-upgrade"},
	},
	features.FailedRetry: {
		{http.MethodPost, "/api/provision/" + matrixProjectA + "/retry"},
	},
	features.SitePreviews: {
		{http.MethodGet, "/api/projects/" + matrixProjectA + "/sites/site-1/previews"},
		{http.MethodPut, "/api/projects/" + matrixProjectA + "/sites/site-1/previews/mode"},
		{http.MethodPut, "/api/projects/" + matrixProjectA + "/sites/site-1/previews/access"},
		{http.MethodDelete, "/api/projects/" + matrixProjectA + "/sites/site-1/previews/pv-1"},
	},
	features.AppPreviews: {
		{http.MethodGet, "/api/projects/" + matrixProjectA + "/apps/app-1/previews"},
		{http.MethodPut, "/api/projects/" + matrixProjectA + "/apps/app-1/previews/mode"},
		{http.MethodPut, "/api/projects/" + matrixProjectA + "/apps/app-1/previews/access"},
		{http.MethodPut, "/api/projects/" + matrixProjectA + "/apps/app-1/previews/variables"},
	},
	features.AppStorage: {
		{http.MethodPost, "/storage/v1/" + matrixProjectA + "/buckets/files/upload-url"},
		{http.MethodGet, "/storage/v1/" + matrixProjectA + "/buckets/files/objects"},
		{http.MethodPut, "/api/projects/" + matrixProjectA + "/storage/buckets/files/access"},
	},
	features.S3: {
		{http.MethodGet, "/api/projects/" + matrixProjectA + "/storage/s3-keys"},
		{http.MethodPost, "/api/projects/" + matrixProjectA + "/storage/s3-keys"},
		{http.MethodDelete, "/api/projects/" + matrixProjectA + "/storage/s3-keys/s3k_1"},
		{http.MethodPost, "/internal/s3gateway/authorize"},
		{http.MethodPost, "/internal/s3gateway/object"},
	},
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
	features.FunctionRuntimeDocker: "TestFunctionHostIsWiredOnlyWhenTheFlagIsOn",
	features.AppDiskRWOP:           "TestDeployApp_AnewDiskIsReadWriteOnceWhenTheFlagIsOff",
	features.AppDiskPreparedSwitch: "TestPreparedSwitch_FlagOffPreparesNothing",
	features.AppBlueGreen:          "TestBlueGreen_FlagOffDeploysRolling",
	features.AppSurgeBilling:       "TestSurge_FlagOffRecordsNothing",
	features.AppCanary:             "TestAppStrategy_CanaryIsRefusedWhileItsFlagIsOff",
	features.MySQLPITR:             "TestMySQLBinlogShippingStartsOnlyWithItsFeature",
	features.LogRetention:          "TestLogPlanSweepStartsOnlyWithItsFeature",
	features.AuthOTP:               "TestAuthOTP_OffHidesTheSwitchEvenWithOAuthOn",
	features.SitesServer:           "TestSites_ServerKindAnswersAsUnmountedWhileOff",
	// The catalog's templates answer as unknown ids while it is off (internal/service).
	features.TemplateCatalog: "TestTemplateCatalog_OffIsInvisible",
	features.HostLogs:        "TestHostLogShippingStartsOnlyWithItsFeature",
	// Off, a single host keeps answering that it builds nothing (ModeSingleHost).
	features.SingleHostBuilds: "TestSiteBuildMode",
	features.AppGitBuilds:     "TestAppBuilds_NothingWiredWhileTheFlagIsOff",
	features.LogDeletion:      "TestLogDeletionStartsOnlyWithItsFeature",
	// Off, credentials keep their old shape (internal/service, internal/handler).
	features.OneTimeCredentials: "TestCredentialsStillCarryThePasswordWhileOneTimeIsOff",
	// Off, a new personal token stays a legacy bearer token (internal/handler).
	features.AccessKeys: "TestCreateToken_FlagOffStaysLegacy",
	// Off, a service account key is an unknown key and no service account table is read (cmd/server).
	features.IAM: "TestServiceAccountKeyWithTheFlagOffIsRefusedLikeAnUnknownKey",
	// Off, the policy gate is next: every answer is as before and nothing is read (cmd/server).
	features.IAMEnforce: "TestIAMEnforcement_FlagOffChangesNoAnswerAndReadsNothing",
	// Only compares and reports: off, no database row is read for the comparison (internal/projectshadow).
	features.ProjectStoreShadow: "TestShadowReadIsSilentWhenTheFlagIsOff",
	// Off, no container route is mounted and the access gate gets no container store (cmd/server).
	features.ProjectContainers: "TestContainerRoutesAreMountedOnlyWithTheirFeature",
	// Only MCP's invoke_function reads it; no route is gated (internal/mcpserver).
	features.FunctionInvoke: "TestDarkToolsFollowTheirFeature",
	// Off, rotation leaves sessions alone, credentials carry no reader and the
	// read address names the owner (internal/service).
	features.DBReadRole: "TestRotationLeavesSessionsAloneWhileTheFlagIsOff",
	// Off, a copies request is refused and the plan's count stands (internal/service); the route is gated in main.go.
	features.DBHA: "TestProvisionCopies_RefusedWhileTheFeatureIsOff",
	// On unless switched off: off, an app and a sign-up are not checked (internal/handler).
	features.ProxyBlock:  "TestAppCreate_AllowsANormalAppAndAnOffFlag",
	features.SignupGuard: "TestRegister_OffFlagAcceptsADisposableAddress",
	// On unless switched off: off, no archive alert is raised and Free keeps the operator's interval.
	features.WALArchiveAlert: "TestWALArchiveSampler_OffWhenTheGuardIsOff",
	features.FreeWALUpload:   "TestTierConfig_GuardOffLeavesTheOperatorsInterval",
	// On unless switched off: off, apps and functions keep the owner's login (internal/service).
	features.AppRuntimeLogin: "TestAppRuntimeLogin_OffKeepsTheOwnerLogin",
	// On unless switched off: off, a function's HTML answer keeps its type (internal/handler).
	features.FunctionHTMLGuard: "TestRuntimeResponseGuardOffKeepsTheFunctionsType",
	// On unless switched off: only MCP's destructive tools read it; no route is gated (internal/mcpserver).
	features.MCPConfirm: "TestTheSwitchedOffGuardDeletesAtOnce",
	// Off, apps deploy by tag and are pulled always (internal/service, internal/k8s).
	features.AppImagePin: "TestDeployApp_FlagOffLeavesTheDeployUnchanged",
	// Off, no guard is started (cmd/server).
	features.CrashLoopGuard: "TestCrashGuard_WantedOnlyWithHostingAndTheFlag",
	// Off, a suspension sends no mail (internal/adminconsole).
	features.SuspensionEmails: "TestSuspendSendsNothingWhileTheFlagIsOff",
	// Off, no retry sweep, no extra alert and the old "retry to continue" text (cmd/server, internal/service).
	features.SelfHeal: "TestSelfHeal_WantedOnlyWithItsFlag",
	// Off, nothing is read from the kubelet or the engine and nothing is stored (cmd/server).
	features.NetMeter: "TestNetMeterSampler_OffWhileTheFlagIsOff",
	// Off, every account resolves as full and the trust tables are never read; no route is gated yet (internal/trust).
	features.LimitedTrial: "TestFlagOffEveryoneIsFullAndNothingIsRead",
	// Off, nothing is evaluated or stored (cmd/server).
	features.BehaviourReview: "TestBehaviourSampler_OffWhileTheFlagIsOff",
	// Admin-only routes: probed with an admin session, which this harness does not carry (cmd/server).
	features.AdminAnalytics: "TestAdminAnalytics_RoutesFollowTheirFlagOnTheRealRouter",
	// Admin-only route: probed with an admin session (cmd/server).
	features.AttackView: "TestAttackView_RoutesFollowTheirFlagOnTheRealRouter",
	// Admin-only routes: probed with an admin session (cmd/server).
	features.DBIsolate: "TestDBIsolation_RoutesFollowTheirFlagOnTheRealRouter",
	// No route: the detector starts only with both flags on, on Kubernetes (EXC-923).
	features.DBGuardAuto: "TestAutoBan_WantedOnlyOnKubernetesWithBothFlagsAndABanStore",
	// No route: off, Services, the endpoint response and Studio are as before (internal/service, internal/handler).
	features.DBIPv6: "TestDBIPv6_FlagOffRendersExactlyAsBefore",
	// Off, no budget is read and no growth step is checked (internal/storage/postgres, internal/planbudget).
	features.PlanBudget: "TestAdmissionIsOffWhileTheFlagIsOff",
	features.CreditBurn: "TestMeteringRunsOnlyOnACloudInstallWithTheFlagOn",
	// Off, no app is rendered with a bandwidth cap or a WebSocket refusal (internal/freelimits).
	features.FreeLimits: "TestFlagOffNoAppIsLimited",
	// No route: the updater only starts while the flag is on, on Kubernetes (EXC-751).
	features.MaintenanceUpdates: "TestMaintenanceUpdates_StartOnlyWhenOnAndOnKubernetes",
	// Decides after the answer has gone and changes nothing: off, no request is queued or checked (internal/iam/shadow).
	features.IAMShadow: "TestShadowNeverChangesAnAnswer",
	// Studio's layout only: the server reports it through /api/config.
	features.StudioV2: "TestConfig_ReportsEveryFeature",
	// A flag with no route of its own: it decides whether a container may hold a second database (EXC-946).
	features.MultiDatabase: "TestBootTakesMultiDatabaseOnEveryHost",
	// The tunnel connector template answers as an unknown id while it is off, catalog on or not (internal/service).
	features.TunnelTemplate: "TestTunnelTemplate_HiddenAndRefusedWhileItsFlagIsOff",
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
	for _, on := range [][]features.Feature{nil, {features.MCP}, features.All()} {
		router, _ := darkFeatureRouter(t, on...)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/config", nil))
		var body struct {
			Features map[string]bool `json:"features"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
			t.Fatalf("decode /api/config: %v", err)
		}
		want := features.Snapshot(t.Context(), features.NewStatic(on...))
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

func TestImageWatcher_RunsOnlyWithThePipelineOn(t *testing.T) {
	hosting := config.AppConfig{AppHostingEnabled: true}
	cases := []struct {
		cfg   config.AppConfig
		flags features.Flags
		want  bool
	}{
		{hosting, features.NewStatic(), false},
		{hosting, nil, false},
		{hosting, features.NewStatic(features.MCP), false},
		{hosting, features.NewStatic(features.Pipeline), true},
		{config.AppConfig{}, features.NewStatic(features.Pipeline), false},
	}
	for _, tc := range cases {
		if got := imageWatcherWanted(t.Context(), tc.cfg, tc.flags); got != tc.want {
			t.Errorf("hosting=%v flags=%v: watcher wanted=%v, want %v", tc.cfg.AppHostingEnabled, tc.flags, got, tc.want)
		}
	}
}

// EXC-662: either sign-in flag makes the redirect list an Admin's to write.
func TestAuthSettingsWritesNeedAnAdminWhileAnySignInFlagIsOn(t *testing.T) {
	put := darkProbe{http.MethodPut, "/api/projects/" + matrixProjectA + "/auth-settings"}
	for _, on := range [][]features.Feature{{features.AuthOAuth}, {features.AuthOTP}} {
		router, developer := darkFeatureRouter(t, on...)
		if w := probeDark(router, put, developer); w.Code != http.StatusForbidden {
			t.Errorf("%v on: a Developer's write answered %d", on, w.Code)
		}
	}
	router, developer := darkFeatureRouter(t)
	if w := probeDark(router, put, developer); w.Code == http.StatusForbidden {
		t.Errorf("both off: a Developer's write was refused (%s)", w.Body.String())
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
