package main

import (
	"context"
	"github.com/excalibase/provisioning-poc/internal/adminconsole"
	"github.com/excalibase/provisioning-poc/internal/banner"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/appregistry"
	"github.com/excalibase/provisioning-poc/internal/apptemplate"
	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/behaviour"
	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/handler"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	custommw "github.com/excalibase/provisioning-poc/internal/middleware"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/sitebuilds"
	"github.com/excalibase/provisioning-poc/internal/testutil"
	"github.com/excalibase/provisioning-poc/internal/testutil/appregistrytest"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
	"github.com/excalibase/provisioning-poc/pkg/vault"
	"github.com/go-chi/chi/v5"
)

// EXC-323: every project-scoped route must bind the path project to the
// caller before its handler runs. These tests drive the REAL router built by
// buildRouter (the production mounts) with fake stores, so a route mounted
// without the gate — or with the gate above the {projectId} segment where it
// is a no-op — fails here.

const (
	matrixProjectA = "proj-a"
	matrixProjectB = "proj-b"
	matrixOrgA     = "org-a"
	matrixOrgB     = "org-b"
	matrixDevID    = "dev-a"
	matrixOtherID  = "member-b"

	callerAnonymous      = "anonymous"
	callerDeveloper      = "developer"
	callerOtherOrg       = "otherOrg"
	callerBoundElsewhere = "boundElsewhere"
	callerReadOnly       = "readOnly"

	matrixAdminID       = "admin-a"
	callerAdminReadOnly = "adminReadOnly"
	callerAdminWrite    = "adminWrite"
	callerAdminSession  = "adminSession"
)

// callers are the principals of the authz matrix, keyed by name; the value
// is the raw bearer token to send ("" = anonymous).
type callers map[string]string

// fakePlatform is the slice of the platform store the router needs.
type fakePlatform struct {
	*fakestore.Orgs
	*fakestore.Tokens
	serviceKeys map[string]*domain.ServiceAccountKey
	accounts    fakeAccounts
	// noSecondStep names the accounts without two-step sign-in on; every other account has it (EXC-990).
	noSecondStep map[string]bool
}

// FindServiceAccountKeyByID makes the fake platform an auth.ServiceAccountKeyLookup.
func (p *fakePlatform) FindServiceAccountKeyByID(_ context.Context, keyID string) (*domain.ServiceAccountKey, error) {
	return p.serviceKeys[keyID], nil
}

func (p *fakePlatform) addServiceAccountKey(key *domain.ServiceAccountKey) {
	if p.serviceKeys == nil {
		p.serviceKeys = map[string]*domain.ServiceAccountKey{}
	}
	p.serviceKeys[key.KeyID] = key
}

// matrixRouter builds the production router over fake stores and returns the
// bearer tokens of each project-route caller class.
func matrixRouter(t *testing.T) (http.Handler, callers) {
	router, project, _ := buildMatrix(t)
	return router, project
}

// buildMatrix builds the production router and both caller sets: the
// project-route principals, and the platform-admin credentials the
// RequirePermission routes are driven with.
func buildMatrix(t *testing.T) (http.Handler, callers, callers) {
	t.Helper()
	return buildMatrixWith(t, config.AppConfig{DeploymentMode: "selfhosted"}, func(*handlerDeps) {
		// the matrix covers every route with every dark feature on
	})
}

// buildMatrixWith is buildMatrix under cfg, with deps adjusted before the router is built.
func buildMatrixWith(t *testing.T, cfg config.AppConfig, adjust func(*handlerDeps)) (http.Handler, callers, callers) {
	t.Helper()
	router, who, admins, _ := buildMatrixPlatform(t, cfg, func(deps *handlerDeps, _ *fakePlatform) { adjust(deps) })
	return router, who, admins
}

// buildMatrixPlatform is buildMatrixWith that also hands over the fake platform store.
func buildMatrixPlatform(t *testing.T, cfg config.AppConfig, adjust func(*handlerDeps, *fakePlatform)) (http.Handler, callers, callers, *fakePlatform) {
	t.Helper()
	instances := fakestore.NewInstances()
	instances.Create(&domain.DatabaseInstance{ProjectID: matrixProjectA, OrgID: matrixOrgA, Status: "ACTIVE"})
	instances.Create(&domain.DatabaseInstance{ProjectID: matrixProjectB, OrgID: matrixOrgB, Status: "ACTIVE"})

	platform := &fakePlatform{Orgs: fakestore.NewOrgs(), Tokens: fakestore.NewTokens()}
	platform.AddMember(matrixOrgA, matrixDevID, domain.OrgRoleDeveloper)
	platform.AddMember(matrixOrgB, matrixOtherID, domain.OrgRoleDeveloper)
	platform.Users[matrixDevID] = &domain.User{ID: matrixDevID, Role: "user", Active: true}
	platform.Users[matrixOtherID] = &domain.User{ID: matrixOtherID, Role: "user", Active: true}

	platform.Users[matrixAdminID] = &domain.User{ID: matrixAdminID, Role: "platform_admin", Active: true}

	who, admins := callers{callerAnonymous: ""}, callers{}
	issue := func(into callers, name, userID string, tok domain.AccessToken) {
		raw := testutil.FixtureToken(name)
		tok.TokenHash = auth.HashToken(raw)
		tok.UserID = userID
		platform.ByHash[tok.TokenHash] = &tok
		into[name] = raw
	}
	issue(who, callerDeveloper, matrixDevID, domain.AccessToken{Scopes: auth.ScopeSession})
	issue(who, callerOtherOrg, matrixOtherID, domain.AccessToken{Scopes: auth.ScopeSession})
	issue(who, callerBoundElsewhere, matrixDevID, domain.AccessToken{ProjectID: matrixProjectB})
	issue(who, callerReadOnly, matrixDevID, domain.AccessToken{ProjectID: matrixProjectA, Scopes: auth.ScopeRead})
	issue(admins, callerAdminReadOnly, matrixAdminID, domain.AccessToken{Scopes: auth.ScopeRead})
	issue(admins, callerAdminWrite, matrixAdminID, domain.AccessToken{Scopes: "read,write"})
	issue(admins, callerAdminSession, matrixAdminID, domain.AccessToken{Scopes: auth.ScopeSession})

	deps := matrixDeps(t, instances)
	deps.orgHandler = handler.NewOrgHandler(platform, nil)
	deps.creditsHandler = matrixCreditsHandler(platform)
	deps.planBudgetHandler = matrixPlanBudgetHandler(platform)
	deps.retainedBackups = matrixRetainedBackups(platform)
	withPlatformContainers(deps, platform)
	adjust(deps, platform)
	return buildRouter(cfg, platform, instances, deps), who, admins, platform
}

// matrixDeps wires the handlers whose registration or reachable path the
// matrix needs. Handlers left nil register fine (method values) and, once the
// gate lets a request through, fail inside the handler — which is still
// distinguishable from a gate refusal.
func matrixDeps(t *testing.T, instances *fakestore.Instances) *handlerDeps {
	containers := fakestore.NewProjects()
	t.Helper()
	dir := t.TempDir()
	mock := k8s.NewMockClient()
	provSvc := service.NewProvisioningService(instances, provisioner.NewFactory(), mock)
	notices := handler.NewNoticeHandler(matrixNotices{})
	console := handler.NewAdminConsoleHandler(matrixConsole{}, matrixConsole{})
	console.SetNotices(notices)
	return &handlerDeps{
		provHandler:           handler.NewProvisioningHandler(provSvc, nil),
		permissionHandler:     handler.NewPermissionHandler(emptyPermissionStore{}, instances, nil),
		adminConsoleHandler:   console,
		replicaHandler:        handler.NewReplicaHandler(provSvc, nil),
		bansOffered:           true,
		noticeHandler:         notices,
		helpBotHandler:        handler.NewHelpBotHandler(matrixHelpBot{}),
		adminAttentionHandler: handler.NewAdminAttentionHandler(adminconsole.NewAttention(matrixAttention{})).WithExecDisks(func() handler.ExecDiskScan { return handler.ExecDiskScan{ScannedAt: time.Now()} }),
		adminBehaviourHandler: handler.NewAdminBehaviourHandler(matrixReviews{}, 14),
		adminSigningKeys:      handler.NewAdminSigningKeysHandler(matrixSigningKeys{}, nil, nil),
		tenantsAdminHandler:   handler.NewAdminTenantContainersHandler(matrixCaps{}),
		abuseTriageHandler:    mustTriageHandler(t, emptyTriageStore{}),
		adminAnalyticsHandler: handler.NewAdminAnalyticsHandler(matrixAnalytics{}),
		adminNetworkHandler:   handler.NewAdminNetworkHandler(matrixAttacks{}),
		dbIsolationHandler:    handler.NewAdminDBIsolationHandler(service.NewSingleHostIsolation(), nil),
		adminAudit:            handler.NewAdminAuditHandler(adminconsole.NewAuditLog(matrixAudit{}), adminconsole.NewUserDetails(matrixAudit{}, nil)),
		sshKeysHandler:        handler.NewSSHKeysHandler(emptySSHKeys{}),
		accountDelete:         matrixAccountDelete(),
		sshBastion:            sshBastionParts{handler: handler.NewSSHBastionHandler(matrixBastion{}).WithEvents(matrixEvents{}, 0), keys: handler.NewSSHBastionKeysHandler(matrixKeyList{}), denyList: handler.NewSSHBastionDenyListHandler(matrixDenyList{})},
		metricsHandler:        handler.NewMetricsHandler(service.NewMetricsService(instances, mock, dir)),
		backupHandler:         handler.NewBackupHandler(service.NewBackupService(instances, mock, dir, nil)),
		perfHandler:           handler.NewPerformanceHandler(service.NewPerformanceService(instances, mock)),
		requestMetricsHandler: handler.NewRequestMetricsHandler(service.NewRequestMetricsService(nil, emptyRequestMetrics{}, instances)),
		queryStatsHandler:     handler.NewQueryStatsHandler(service.NewQueryStatsService(instances, provSvc, nil, features.NewStatic(features.All()...))),
		auditHandler:          handler.NewAuditHandler(service.NewAuditService(instances, mock, provSvc)),
		snapshotHandler:       handler.NewSnapshotHandler(service.NewSnapshotService(instances, mock)),
		migrationHandler:      handler.NewMigrationHandler(service.NewMigrationService(instances, nil, service.NewMigrationHistory(service.NewMemoryMigrationHistoryStore(), dir))),
		alertHandler:          handler.NewAlertHandler(service.NewAlertingService(dir)),
		setupHandler:          handler.NewSetupHandler(service.NewOperatorSetupService(mock)),
		pgHandler:             handler.NewParameterGroupHandler(&fakeParameterGroups{groups: map[string]*domain.ParameterGroup{}}),
		// The app store talks to a database that never connects: the matrix
		// asserts authorization outcomes, and a failed query is a 500, which
		// is not a gate refusal.
		// Its lookup answers an ordinary app: the preview guard runs ahead of the role gates and must not mask them.
		appHandler:          handler.NewAppHandler(appReads{Store: apphost.NewPostgresAppStore(offlineDB(t))}, handler.NewProjectSourceLookup(instances, service.NewOrgPlanTiers(instances, fakestore.NewOrgs())), apphost.Route{}),
		appSecretHandler:    handler.NewAppSecretHandler(apphost.NewPostgresAppStore(offlineDB(t)), nil),
		registryCredHandler: handler.NewRegistryCredentialHandler(nil),
		// No Cloudflare: past the gates every site route answers 503, which is not a gate refusal.
		siteHandler: handler.NewSiteHandler(nil),
		// No auth service: past the gates the end-user routes answer 503,
		// which is not a gate refusal.
		endUsersHandler: handler.NewEndUsersHandler(nil, instances, nil, nil),
		appLogHandler: handler.NewAppLogHandler(service.NewAppLogService(
			apphost.NewPostgresAppStore(offlineDB(t)), instances, k8s.NewMockClient())),
		appDomainHandler: handler.NewAppDomainHandler(service.NewAppDomainService(apphost.NewPostgresAppStore(offlineDB(t)),
			apphost.NewPostgresDomainStore(offlineDB(t)), mock, instances, nil,
			service.NewAppDeployService(apphost.NewPostgresAppStore(offlineDB(t)), apphost.NewPostgresDeployStore(offlineDB(t)),
				mock, instances, nil, k8s.AppRenderOptions{}),
			apphost.Route{}, k8s.AppDomainOptions{}, nil)),
		appNetworkHandler: handler.NewAppNetworkHandler(service.NewAppNetworkService(
			matrixAppNetworkSettings{}, instances, mock, nil)),
		// No vault: past the gates the shared-variable routes answer 503, which is not a gate refusal.
		sharedVariablesHandler: handler.NewSharedVariablesHandler(nil, nil),
		appTemplateHandler:     matrixTemplateHandler(t, instances),
		rlUnauth:               custommw.RateLimit(custommw.PerIP, 1000, time.Minute),
		rlProviderSignIn:       custommw.RateLimit(custommw.PerIP, 1000, time.Minute),
		rlStatus:               custommw.RateLimit(custommw.PerIP, 1000, time.Minute),
		rlAuthed:               custommw.RateLimit(custommw.PerUser, 1000, time.Minute),
		rlDataPlane:            custommw.RateLimit(custommw.PerProjectAndUser, 1000, time.Second),
		rlMailSend:             custommw.RateLimit(custommw.PerUser, 1000, time.Minute),
		rlTokenCreate:          custommw.RateLimit(custommw.PerUser, 1000, time.Minute),
		rlOrgCreate:            custommw.RateLimit(custommw.PerUser, 1000, time.Minute),
		rlMetricsScrape:        custommw.RateLimit(custommw.PerProjectAndUser, 1000, time.Minute),
		// No platform DB: past the gates both answer from empty fakes.
		metricsKeysHandler:     handler.NewMetricsKeysHandler(fakestore.NewTokens(), nil),
		metricsEndpointHandler: handler.NewMetricsEndpointHandler(storedTotals{}),
		logDrainsHandler:       handler.NewLogDrainsHandler(matrixLogDrains(instances), nil),
		hostMonitoringHandler:  matrixHostMonitoring(),
		majorUpgradeHandler:    handler.NewMajorUpgradeHandler(matrixMajorUpgrades{}, nil),
		logForwarderHandler:    handler.NewLogForwarderHandler(matrixLogDrains(instances), "matrix-forwarder-token"),
		wakerHandler:           matrixWaker(t),
		projectWakeHandler:     matrixProjectWake(t),
		registryToken:          matrixRegistryToken(t),
		internalRegistryH:      handler.NewInternalRegistryHandler(service.NewPullRotationService(appregistry.NewGenerations(memVault{}), appregistrytest.New(t), instances, k8s.NewMockClient())),
		// Past the gates the app git routes answer single-host's 503, never an unmounted 404.
		siteBuilds: siteBuilds{apps: handler.NewAppGitHandler(sitebuilds.NewService(nil, nil, nil, nil, nil,
			sitebuilds.Options{Mode: sitebuilds.ModeSingleHost}))},
		// The matrix only asserts authz outcomes; a nil recorder makes the
		// activity middleware a transparent pass-through.
		activity:          custommw.ProjectActivity(nil),
		mcpAudit:          &discardAudit{},
		features:          features.NewStatic(features.All()...),
		containerFinder:   containers,
		containerProjects: handler.NewContainerProjectHandler(containers, fakestore.NewOrgs(), unlimitedProjects),
		// Past the gates a backfill answers from empty fakes, which is not a gate refusal.
		backfillHandler: matrixBackfills(instances),
	}
}

func unlimitedProjects(context.Context, string) (int, error) { return 0, nil }

// withPlatformContainers has the container API read the same org memberships the gate does.
func withPlatformContainers(deps *handlerDeps, platform *fakePlatform) {
	containers := fakestore.NewProjects()
	deps.containerFinder = containers
	deps.containerProjects = handler.NewContainerProjectHandler(containers, platform.Orgs, unlimitedProjects)
	deps.iamHandler = matrixIAMHandler(platform)
}

func matrixRequest(router http.Handler, method, path, token string) int {
	req := httptest.NewRequest(method, path, strings.NewReader("{}"))
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	return w.Code
}

// gateRefusal reports whether the status is one the project gate emits.
func gateRefusal(code int) bool {
	return code == http.StatusUnauthorized || code == http.StatusForbidden ||
		code == http.StatusNotFound || code == http.StatusMethodNotAllowed
}

func isMutating(method string) bool {
	return method != http.MethodGet && method != http.MethodHead
}

// projectRoute is one representative endpoint per route group, with the org
// role the mount requires beyond membership.
type projectRoute struct {
	group, method, path, minRole string
}

var projectRoutes = []projectRoute{
	{"provision status", http.MethodGet, "/api/provision/proj-a/", domain.OrgRoleViewer},
	{"provision credentials", http.MethodGet, "/api/provision/proj-a/credentials", domain.OrgRoleAdmin},
	{"provision delete", http.MethodDelete, "/api/provision/proj-a/", domain.OrgRoleAdmin},
	{"collection switch on", http.MethodPut, "/api/provision/proj-a/documentdb/collections/orders", domain.OrgRoleAdmin},
	{"collection switch off", http.MethodDelete, "/api/provision/proj-a/documentdb/collections/orders", domain.OrgRoleAdmin},
	{"collection live check", http.MethodGet, "/api/provision/proj-a/documentdb/live-check", domain.OrgRoleDeveloper},
	{"collection readers", http.MethodPut, "/api/provision/proj-a/documentdb/collections/orders/readers/", domain.OrgRoleDeveloper},
	{"collection list", http.MethodGet, "/api/provision/proj-a/documentdb/collections/", domain.OrgRoleViewer},
	{"collection fields", http.MethodPatch, "/api/provision/proj-a/documentdb/collections/orders", domain.OrgRoleAdmin},
	{"provision pause", http.MethodPost, "/api/provision/proj-a/pause", domain.OrgRoleAdmin},
	{"provision resume", http.MethodPost, "/api/provision/proj-a/resume", domain.OrgRoleAdmin},
	{"backup list", http.MethodGet, "/api/provision/proj-a/backup/list", domain.OrgRoleAdmin},
	{"backup trigger", http.MethodPost, "/api/provision/proj-a/backup/trigger", domain.OrgRoleAdmin},
	{"migrations", http.MethodGet, "/api/provision/proj-a/migrations/", domain.OrgRoleDeveloper},
	{"permission document", http.MethodGet, "/api/provision/proj-a/permissions/", domain.OrgRoleDeveloper},
	{"advisors", http.MethodGet, "/api/provision/proj-a/advisors", domain.OrgRoleDeveloper},
	{"schema browse", http.MethodGet, "/api/schema/proj-a/tables", domain.OrgRoleViewer},
	{"schema ddl", http.MethodPost, "/api/schema/proj-a/ddl", domain.OrgRoleDeveloper},
	{"schema sql check", http.MethodPost, "/api/schema/proj-a/check", domain.OrgRoleDeveloper},
	{"schema plan", http.MethodPost, "/api/schema/proj-a/explain", domain.OrgRoleDeveloper},
	{"activity read", http.MethodGet, "/api/provision/proj-a/activity/", domain.OrgRoleViewer},
	{"activity cancel", http.MethodPost, "/api/provision/proj-a/activity/cancel", domain.OrgRoleDeveloper},
	{"functions list", http.MethodGet, "/api/projects/proj-a/functions/", domain.OrgRoleViewer},
	{"functions deploy", http.MethodPost, "/api/projects/proj-a/functions/", domain.OrgRoleDeveloper},
	{"functions egress read", http.MethodGet, "/api/projects/proj-a/functions/egress", domain.OrgRoleDeveloper},
	{"functions egress write", http.MethodPut, "/api/projects/proj-a/functions/egress", domain.OrgRoleDeveloper},
	{"schema apply", http.MethodPost, "/api/projects/proj-a/schema/apply", domain.OrgRoleDeveloper},
	{"project info", http.MethodGet, "/api/projects/proj-a/info/", domain.OrgRoleViewer},
	{"project access", http.MethodGet, "/api/projects/proj-a/access/", domain.OrgRoleViewer},
	{"realtime tables", http.MethodGet, "/api/projects/proj-a/realtime/tables", domain.OrgRoleViewer},
	{"realtime enable-all", http.MethodPost, "/api/projects/proj-a/realtime/enable-all", domain.OrgRoleViewer},
	{"database bans read", http.MethodGet, "/api/projects/proj-a/db-endpoint/bans/", domain.OrgRoleDeveloper},
	{"database bans add", http.MethodPost, "/api/projects/proj-a/db-endpoint/bans/", domain.OrgRoleAdmin},
	{"database bans lift", http.MethodDelete, "/api/projects/proj-a/db-endpoint/bans/", domain.OrgRoleAdmin},
	{"project alerts", http.MethodGet, "/api/alerts/project/proj-a", domain.OrgRoleViewer},
}

// expectedFor derives the matrix cell: anonymous 401; anyone the project is
// not visible to 404; a caller who can see it but lacks role or scope 403;
// otherwise the request must reach the handler.
func expectedFor(caller string, route projectRoute) (int, bool) {
	adminOnly := route.minRole == domain.OrgRoleAdmin
	switch caller {
	case callerAnonymous:
		return http.StatusUnauthorized, true
	case callerOtherOrg, callerBoundElsewhere:
		return http.StatusNotFound, true
	case callerReadOnly:
		if isMutating(route.method) || adminOnly {
			return http.StatusForbidden, true
		}
	case callerDeveloper:
		if adminOnly {
			return http.StatusForbidden, true
		}
	}
	return 0, false
}

func TestProjectRouteAuthzMatrix(t *testing.T) {
	router, who := matrixRouter(t)
	for _, route := range projectRoutes {
		for caller, token := range who {
			t.Run(route.group+"/"+caller, func(t *testing.T) {
				code := matrixRequest(router, route.method, route.path, token)
				want, refused := expectedFor(caller, route)
				if refused && code != want {
					t.Fatalf("%s %s as %s: got %d want %d", route.method, route.path, caller, code, want)
				}
				if !refused && gateRefusal(code) {
					t.Fatalf("%s %s as %s: gate refused with %d, expected the handler to run", route.method, route.path, caller, code)
				}
			})
		}
	}
}

// publicProjectPrefixes carry a {projectId} but are not Studio/PAT routes:
// end-user function invocation, runtime-to-control-plane callbacks and public
// object reads authenticate their own way. Platform-admin and org routes keep
// their own gates and are pinned by their own tests.
var publicProjectPrefixes = []string{"/functions/v1/", "/internal/", "/storage/v1/", "/api/admin/", "/api/orgs/"}

func isPublicProjectRoute(pattern string) bool {
	for _, prefix := range publicProjectPrefixes {
		if strings.HasPrefix(pattern, prefix) {
			return true
		}
	}
	return false
}

// concretePath turns a chi pattern into a request path aimed at proj-a.
func concretePath(pattern string) string {
	path := strings.ReplaceAll(pattern, "{projectId}", matrixProjectA)
	path = strings.ReplaceAll(path, "*", "x")
	for strings.Contains(path, "{") {
		start := strings.Index(path, "{")
		end := strings.Index(path, "}")
		path = path[:start] + "x" + path[end+1:]
	}
	return path
}

// TestEveryProjectRouteIsGated walks the real router: every registered route
// whose pattern names {projectId} (outside the public prefixes) must refuse an
// anonymous caller with 401 and a member of another org with 404.
func TestEveryProjectRouteIsGated(t *testing.T) {
	router, who := matrixRouter(t)
	mux, ok := router.(*chi.Mux)
	if !ok {
		t.Fatal("buildRouter must return a *chi.Mux")
	}
	seen := 0
	walk := func(method, pattern string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		if !strings.Contains(pattern, "{projectId}") || isPublicProjectRoute(pattern) {
			return nil
		}
		seen++
		path := concretePath(pattern)
		if code := matrixRequest(router, method, path, who[callerAnonymous]); code != http.StatusUnauthorized {
			t.Errorf("%s %s: anonymous got %d want 401", method, pattern, code)
		}
		if code := matrixRequest(router, method, path, who[callerOtherOrg]); code != http.StatusNotFound {
			t.Errorf("%s %s: other-org member got %d want 404", method, pattern, code)
		}
		return nil
	}
	if err := chi.Walk(mux, walk); err != nil {
		t.Fatal(err)
	}
	if seen < len(projectRoutes) {
		t.Fatalf("walked only %d project routes; the router lost mounts", seen)
	}
}

// EXC-396: a token's scopes must decide which methods it may use on EVERY
// authenticated route. Before this, scope enforcement lived only inside
// RequireProjectAccess, so a read-only PAT owned by a platform admin could
// write anything the {projectId} routes did not cover.

// fakeParameterGroups is an in-memory store so the parameter-group routes
// answer for real instead of panicking on a nil dependency.
type fakeParameterGroups struct {
	groups map[string]*domain.ParameterGroup
}

func (f *fakeParameterGroups) Save(pg *domain.ParameterGroup) error {
	f.groups[pg.Name] = pg
	return nil
}
func (f *fakeParameterGroups) FindByName(name string) (*domain.ParameterGroup, error) {
	return f.groups[name], nil
}
func (f *fakeParameterGroups) FindAll() ([]*domain.ParameterGroup, error) {
	out := make([]*domain.ParameterGroup, 0, len(f.groups))
	for _, pg := range f.groups {
		out = append(out, pg)
	}
	return out, nil
}
func (f *fakeParameterGroups) Delete(name string) error {
	delete(f.groups, name)
	return nil
}

// permissionRoutes are representative endpoints from the route families
// guarded by RequirePermission or bare RequireAuth — every family that has no
// {projectId} and therefore never met a scope check.
// permissionRoute is one representative endpoint. unrestrictedOnly marks the
// service-account lifecycle, which refuses ANY narrowed PAT (EXC-396), not
// just a read-only one.
type permissionRoute struct {
	group, method, path string
	unrestrictedOnly    bool
}

var permissionRoutes = []permissionRoute{
	{group: "parameter groups read", method: http.MethodGet, path: "/api/parameter-groups/"},
	{group: "parameter groups create", method: http.MethodPost, path: "/api/parameter-groups/", unrestrictedOnly: true},
	{group: "parameter groups update", method: http.MethodPut, path: "/api/parameter-groups/pg-1", unrestrictedOnly: true},
	{group: "parameter groups delete", method: http.MethodDelete, path: "/api/parameter-groups/pg-1", unrestrictedOnly: true},
	{group: "platform users read", method: http.MethodGet, path: "/api/auth/users/"},
	{group: "platform users create", method: http.MethodPost, path: "/api/auth/users/", unrestrictedOnly: true},
	{group: "platform users delete", method: http.MethodDelete, path: "/api/auth/users/u-1", unrestrictedOnly: true},
	{group: "service accounts read", method: http.MethodGet, path: "/api/admin/service-accounts/"},
	{group: "service accounts create", method: http.MethodPost, path: "/api/admin/service-accounts/", unrestrictedOnly: true},
	{group: "tier config read", method: http.MethodGet, path: "/api/admin/tiers/"},
	{group: "tier config update", method: http.MethodPut, path: "/api/admin/tiers/STANDARD", unrestrictedOnly: true},
	{group: "admin force drop", method: http.MethodDelete, path: "/api/admin/projects/proj-a", unrestrictedOnly: true},
	{group: "admin console users", method: http.MethodGet, path: "/api/admin/console/users", unrestrictedOnly: true},
	{group: "admin attention suspensions", method: http.MethodGet, path: "/api/admin/attention/suspensions", unrestrictedOnly: true},
	{group: "admin behaviour reviews", method: http.MethodGet, path: "/api/admin/behaviour/reviews", unrestrictedOnly: true},
	{group: "admin behaviour dismiss", method: http.MethodPost, path: "/api/admin/behaviour/reviews/dismiss", unrestrictedOnly: true},
	{group: "admin attention exec disks", method: http.MethodGet, path: "/api/admin/attention/exec-disks", unrestrictedOnly: true},
	{group: "admin tenant containers net raw", method: http.MethodGet, path: "/api/admin/tenant-containers/net-raw", unrestrictedOnly: true},
	{group: "admin tenant containers recreate", method: http.MethodPost, path: "/api/admin/tenant-containers/net-raw/recreate", unrestrictedOnly: true},
	{group: "admin attention stuck containers", method: http.MethodGet, path: "/api/admin/attention/stuck-containers", unrestrictedOnly: true},
	{group: "admin attention stuck account deletions", method: http.MethodGet, path: "/api/admin/attention/stuck-account-deletions", unrestrictedOnly: true},
	{group: "admin signing key status", method: http.MethodGet, path: "/api/admin/signing-key/status", unrestrictedOnly: true},
	{group: "admin signing key stage", method: http.MethodPost, path: "/api/admin/signing-key/stage", unrestrictedOnly: true},
	{group: "admin signing key promote", method: http.MethodPost, path: "/api/admin/signing-key/promote", unrestrictedOnly: true},
	{group: "admin signing key retire", method: http.MethodPost, path: "/api/admin/signing-key/retire", unrestrictedOnly: true},
	{group: "admin signing key emergency", method: http.MethodPost, path: "/api/admin/signing-key/emergency", unrestrictedOnly: true},
	{group: "admin signing key mirror legacy", method: http.MethodPost, path: "/api/admin/signing-key/mirror-legacy", unrestrictedOnly: true},
	{group: "admin attention failed projects", method: http.MethodGet, path: "/api/admin/attention/failed-projects", unrestrictedOnly: true},
	{group: "admin console suspend", method: http.MethodPost, path: "/api/admin/console/users/u-1/suspend", unrestrictedOnly: true},
}

// refusedBy reports whether the caller must be refused on the route.
func refusedBy(caller string, route permissionRoute) bool {
	// An unrestricted-only route refuses a narrowed token whatever the method:
	// the admin console's reads are cross-tenant personal data.
	if route.unrestrictedOnly && (caller == callerAdminReadOnly || caller == callerAdminWrite) {
		return true
	}
	if !isMutating(route.method) {
		return false
	}
	if caller == callerAdminReadOnly {
		return true
	}
	return route.unrestrictedOnly && caller == callerAdminWrite
}

func TestPermissionRouteScopeMatrix(t *testing.T) {
	router, _, admins := buildMatrix(t)
	for _, route := range permissionRoutes {
		for caller, token := range admins {
			t.Run(route.group+"/"+caller, func(t *testing.T) {
				code := matrixRequest(router, route.method, route.path, token)
				if refusedBy(caller, route) {
					if code != http.StatusForbidden {
						t.Fatalf("%s %s as %s: got %d want 403", route.method, route.path, caller, code)
					}
					return
				}
				if gateRefusal(code) {
					t.Fatalf("%s %s as %s: gate refused with %d, expected the handler to run", route.method, route.path, caller, code)
				}
			})
		}
	}
}

// matrixAppNetworkSettings reads every project as off; the matrix only asserts gates.
type matrixAppNetworkSettings struct{}

func (matrixAppNetworkSettings) GetAppPrivateNetwork(context.Context, string) (bool, error) {
	return false, nil
}
func (matrixAppNetworkSettings) SetAppPrivateNetwork(context.Context, string, bool) error { return nil }

// matrixTemplateHandler reads apps from a database that never connects, so a
// request the gate lets through fails inside the handler, never as a refusal.
func matrixTemplateHandler(t *testing.T, instances *fakestore.Instances) *handler.AppTemplateHandler {
	t.Helper()
	catalog, err := apptemplate.Builtins()
	if err != nil {
		t.Fatal(err)
	}
	plans := service.NewOrgPlanTiers(instances, fakestore.NewOrgs())
	return handler.NewAppTemplateHandler(service.NewAppTemplateService(catalog, service.AppTemplateDeps{
		Apps: apphost.NewPostgresAppStore(offlineDB(t)), Projects: instances, Plans: plans,
	}))
}

// matrixLogDrains has no vault or log store: past the gates a create is
// refused and a list is empty.
func matrixLogDrains(instances *fakestore.Instances) *service.LogDrainService {
	return service.NewLogDrainService(service.LogDrainDeps{Store: fakestore.NewLogDrains(),
		Instances: func(projectID string) (*domain.DatabaseInstance, error) {
			inst, err := instances.FindByProjectID(projectID)
			if err != nil || inst == nil {
				return nil, service.ErrProjectNotFound
			}
			return inst, nil
		}})
}

// matrixConsole answers the admin console from nothing: the matrix asserts
// who is let through, so a request past the gates must reach a handler that
// answers instead of panicking on a missing store.
// matrixNotices answers the Studio notice banner's routes without a database (EXC-950).
type matrixNotices struct{}

func (matrixNotices) Create(context.Context, banner.Actor, banner.Input) (banner.Notice, error) {
	return banner.Notice{ID: "n1"}, nil
}
func (matrixNotices) End(context.Context, banner.Actor, string) error { return nil }
func (matrixNotices) Recent(context.Context) ([]banner.Notice, error) {
	return []banner.Notice{}, nil
}
func (matrixNotices) Active(context.Context) (*banner.Notice, error) { return nil, nil }

type matrixConsole struct{}

func (matrixConsole) Users(context.Context, adminconsole.UserQuery) (adminconsole.Page[adminconsole.UserRow], error) {
	return adminconsole.Page[adminconsole.UserRow]{Items: []adminconsole.UserRow{}}, nil
}
func (matrixConsole) Orgs(context.Context, adminconsole.OrgQuery) (adminconsole.Page[adminconsole.OrgRow], error) {
	return adminconsole.Page[adminconsole.OrgRow]{Items: []adminconsole.OrgRow{}}, nil
}
func (matrixConsole) Overview(context.Context) (*adminconsole.Overview, error) {
	return &adminconsole.Overview{}, nil
}
func (matrixConsole) Project(context.Context, adminconsole.Actor, string, string) (*adminconsole.ProjectDetail, error) {
	return nil, adminconsole.ErrProjectNotFound
}
func (matrixConsole) Suspend(context.Context, adminconsole.Actor, string, adminconsole.Reason) (*adminconsole.Result, error) {
	return &adminconsole.Result{}, nil
}
func (matrixConsole) Unsuspend(context.Context, adminconsole.Actor, string, string) (*adminconsole.Result, error) {
	return &adminconsole.Result{}, nil
}

// matrixAttention answers the paged lists from nothing, like matrixConsole.
type matrixAttention struct{}

func (matrixAttention) ListSuspended(context.Context, adminconsole.AttentionQuery) (adminconsole.CursorPage[adminconsole.SuspendedBrief], error) {
	return adminconsole.CursorPage[adminconsole.SuspendedBrief]{Items: []adminconsole.SuspendedBrief{}}, nil
}
func (matrixAttention) ListFailedProjects(context.Context, adminconsole.AttentionQuery) (adminconsole.CursorPage[adminconsole.ProjectBrief], error) {
	return adminconsole.CursorPage[adminconsole.ProjectBrief]{Items: []adminconsole.ProjectBrief{}}, nil
}
func (matrixAttention) ListStuckContainers(context.Context, adminconsole.AttentionQuery) (adminconsole.CursorPage[adminconsole.StuckContainerBrief], error) {
	return adminconsole.CursorPage[adminconsole.StuckContainerBrief]{Items: []adminconsole.StuckContainerBrief{}}, nil
}

// matrixReviews answers the behaviour review routes from nothing, like matrixConsole.
type matrixReviews struct{}

func (matrixReviews) ListReviews(context.Context, string, bool, int) ([]behaviour.Review, int, error) {
	return nil, 0, nil
}
func (matrixReviews) DismissReviews(context.Context, behaviour.Dismissal) error { return nil }

// matrixAnalytics answers the analytics routes from nothing, like matrixConsole.
type matrixAnalytics struct{}

func (matrixAnalytics) UserAnalytics(context.Context, int) (*adminconsole.UserAnalytics, error) {
	return &adminconsole.UserAnalytics{}, nil
}
func (matrixAnalytics) AbuseAnalytics(context.Context, int) (*adminconsole.AbuseAnalytics, error) {
	return &adminconsole.AbuseAnalytics{}, nil
}
func (matrixAnalytics) TrafficAnalytics(context.Context, int) (*adminconsole.TrafficAnalytics, error) {
	return &adminconsole.TrafficAnalytics{}, nil
}
func (matrixAnalytics) StorageAnalytics(context.Context, int) (*adminconsole.StorageAnalytics, error) {
	return &adminconsole.StorageAnalytics{}, nil
}
func (matrixAnalytics) CreditAnalytics(context.Context, int) (*adminconsole.CreditAnalytics, error) {
	return &adminconsole.CreditAnalytics{}, nil
}

// EXC-757: outside /admin a human platform admin is a customer. Every
// /api/orgs/{orgId}/... route, invite path included, answers 404 to a platform
// admin who does not belong to that org, whatever the method.
func TestForeignPlatformAdminGetsNothingFromOrgRoutes(t *testing.T) {
	router, _, admins, _ := buildMatrixPlatform(t, config.AppConfig{DeploymentMode: "selfhosted"}, func(deps *handlerDeps, platform *fakePlatform) {
		deps.orgHandler = handler.NewOrgHandler(platform, nil)
		configureOrgHandler(deps.orgHandler, nil, goodStandingGuard(nil), nil, nil)
	})
	mux, ok := router.(*chi.Mux)
	if !ok {
		t.Fatal("buildRouter must return a *chi.Mux")
	}
	seen := 0
	walk := func(method, pattern string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		if !strings.Contains(pattern, "/api/orgs/{orgId}") {
			return nil
		}
		seen++
		path := strings.ReplaceAll(pattern, "{orgId}", matrixOrgA)
		path = concretePath(path)
		if code := matrixRequest(router, method, path, admins[callerAdminSession]); code != http.StatusNotFound {
			t.Errorf("%s %s: foreign platform admin got %d, want 404", method, pattern, code)
		}
		return nil
	}
	if err := chi.Walk(mux, walk); err != nil {
		t.Fatal(err)
	}
	if seen < 8 {
		t.Fatalf("walked only %d org routes; the router lost mounts", seen)
	}
}

// emptyPermissionStore holds no permissions and accepts every write, so the
// permission routes answer past the gates instead of dereferencing a nil store.
type emptyPermissionStore struct{}

func (emptyPermissionStore) Document(_ context.Context, projectID string) (*domain.PermissionDocument, error) {
	return &domain.PermissionDocument{ProjectID: projectID, Tables: []domain.TablePermissions{},
		Functions: []domain.TrackedFunction{}, FunctionPermissions: []domain.FunctionPermission{}}, nil
}

func (emptyPermissionStore) PutPermission(context.Context, domain.TablePermission) (bool, error) {
	return true, nil
}

func (emptyPermissionStore) DeletePermission(context.Context, string, string, string, string) error {
	return nil
}

func (emptyPermissionStore) TrackFunction(context.Context, domain.TrackedFunction) error { return nil }

func (emptyPermissionStore) UntrackFunction(context.Context, string, string) error { return nil }

func (emptyPermissionStore) PutFunctionPermission(context.Context, string, string, string) error {
	return nil
}

func (emptyPermissionStore) DeleteFunctionPermission(context.Context, string, string, string) error {
	return nil
}

// matrixSigningKeys answers the signing-key routes from nothing, like matrixConsole.
type matrixSigningKeys struct{}

func (matrixSigningKeys) Stage() error        { return nil }
func (matrixSigningKeys) Promote() error      { return nil }
func (matrixSigningKeys) Retire() error       { return nil }
func (matrixSigningKeys) Emergency() error    { return nil }
func (matrixSigningKeys) MirrorLegacy() error { return nil }
func (matrixSigningKeys) Status() (vault.RingStatus, error) {
	return vault.RingStatus{}, nil
}

// matrixCaps is the engine with nothing holding NET_RAW: the matrix asks who may reach the routes, not what they do.
type matrixCaps struct{}

func (matrixCaps) ContainersWithNetRaw(context.Context) ([]provisioner.NetRawContainer, error) {
	return nil, nil
}
func (matrixCaps) RecreateWithoutNetRaw(context.Context, string) error { return nil }
