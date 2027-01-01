package main

import (
	"database/sql"
	"encoding/json"
	"log"
	"net/http"
	"strings"
	"time"

	custommw "github.com/excalibase/provisioning-poc/internal/middleware"

	"github.com/excalibase/provisioning-poc/internal/adminaccess"
	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/handler"
	"github.com/excalibase/provisioning-poc/internal/lookuplimit"
	"github.com/excalibase/provisioning-poc/internal/mcpserver"
	"github.com/excalibase/provisioning-poc/internal/metrics"
	"github.com/excalibase/provisioning-poc/internal/pgkeepalive"
	"github.com/excalibase/provisioning-poc/internal/ratelimit"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
)

// logsRoute is where a project, a function and an app each serve their logs, which a read-only token may not read.
const logsRoute = "/logs"

// secretsRoute is where a project lists its secret names and its edge functions keep theirs.
const secretsRoute = "/secrets"

// allowListRoutes mounts the allow-list even before its service is wired,
// answering 503 until it is.
func (d *handlerDeps) allowListRoutes() func(chi.Router) {
	if d.dbAllowListHandler == nil {
		return handler.NewDBAllowListHandler(nil, nil).Routes
	}
	return d.dbAllowListHandler.Routes
}

// routerStores is the slice of the platform store the router itself needs:
// token lookup for ExtractAuth and org membership for the project gates.
// Narrow on purpose so the authz tests can drive the real mounts with fakes.
type routerStores interface {
	auth.TokenLookup
	storage.OrgStore
}

// creditTermsBody is the terms a sign-up box links and records.
type creditTermsBody struct {
	TermsVersion string `json:"termsVersion"`
	TermsURL     string `json:"termsUrl"`
	// BillingStartsAt (RFC3339, UTC) is announced to Studio only while it is still ahead: the
	// date usage billing begins. Absent when none is set or it has passed.
	BillingStartsAt string `json:"billingStartsAt,omitempty"`
}

// serveConfig answers what the studio must know before login: the deployment
// mode, and whether app hosting is mounted so it never links to a 404.
func serveConfig(cfg config.AppConfig, flags features.Flags) http.HandlerFunc {
	return serveConfigAt(cfg, flags, time.Now)
}

// serveConfigAt is serveConfig with the clock the billing announcement is judged on.
func serveConfigAt(cfg config.AppConfig, flags features.Flags, now func() time.Time) http.HandlerFunc {
	type configBody struct {
		DeploymentMode string `json:"deploymentMode"`
		AppHosting     bool   `json:"appHosting"`
		// Sites is whether this install can publish sites (EXC-353).
		Sites bool `json:"sites"`
		// SiteGitBuilds is git builds switched on (EXC-354); single-host then answers why it offers none.
		SiteGitBuilds bool `json:"siteGitBuilds"`
		CustomDomains bool `json:"customDomains"`
		// SiteCustomDomains is whether sites may take custom domains (EXC-614).
		SiteCustomDomains bool `json:"siteCustomDomains"`
		// Features is what ships dark and whether it is on (EXC-554).
		Features map[string]bool `json:"features"`
		// The public API base Studio's connect snippets point at (the SDK's url).
		APIURL string `json:"apiUrl"`
		// AdminHost is where the operator console is also served (EXC-757).
		AdminHost string `json:"adminHost,omitempty"`
		// AdminConsole is false when the console is switched off, so Studio hides it.
		AdminConsole bool `json:"adminConsole"`
		// Credits is the credit terms Studio's sign-up box asks about; absent while credits are off (EXC-866).
		Credits *creditTermsBody `json:"credits,omitempty"`
		// SupportEmail is where a customer writes to add credit or appeal; the same address the mails give.
		SupportEmail string `json:"supportEmail,omitempty"`
		// SingleHost is true on a Docker/Podman install, which runs one copy of each database (ADR 0038).
		SingleHost bool `json:"singleHost,omitempty"`
		// MySQL is whether new MySQL projects may be created here, so Studio offers the engine only then.
		MySQL bool `json:"mysql"`
		// Functions is false on an install with no function runtime, so Studio says so instead of offering a deploy (EXC-965).
		Functions bool `json:"functions"`
		// Storage is false on an install with no file storage, whose storage routes are not mounted (EXC-1035).
		Storage bool `json:"storage"`
		// Serverless is whether new databases may be serverless here: the warm pool is on and clients can reach the waker (EXC-996).
		Serverless bool `json:"serverless"`
		// StandbyMaxMinutes is the longest an app may keep its old copies warm after a blue-green switch (EXC-918).
		StandbyMaxMinutes int `json:"standbyMaxMinutes"`
		// HelpBot is whether Studio may offer the help assistant (EXC-1190).
		HelpBot bool `json:"helpBot"`
	}
	return func(w http.ResponseWriter, r *http.Request) {
		body := configBody{DeploymentMode: cfg.DeploymentMode, AppHosting: cfg.AppHostingEnabled, Sites: cfg.SitesAvailable(),
			SiteGitBuilds: cfg.SiteGitBuildsOn(),
			CustomDomains: customDomainsOn(cfg), SiteCustomDomains: cfg.SitesCustomDomainsAvailable(), Features: reportedFeatures(cfg, features.Snapshot(r.Context(), flags)),
			APIURL: strings.TrimRight(cfg.PublicBaseURL, "/"), AdminHost: cfg.AdminHost, AdminConsole: !cfg.AdminConsoleDisabled(), SupportEmail: cfg.SupportEmail,
			SingleHost: cfg.ProvisionerMode == singleHostMode, MySQL: cfg.MySQLCreationOn(), Functions: cfg.FunctionsAvailable(), Storage: cfg.FileStorage.Configured(), Serverless: cfg.ServerlessOffered(), StandbyMaxMinutes: standbyMaxMinutes(cfg), HelpBot: cfg.HelpBot.Enabled()}
		if features.Enabled(r.Context(), flags, features.Credits) {
			body.Credits = &creditTermsBody{TermsVersion: cfg.Credits.TermsVersion, TermsURL: cfg.Credits.TermsURL, BillingStartsAt: announcedBillingStart(cfg, now())}
		}
		w.Header().Set(contentTypeHeader, jsonContentType)
		if err := json.NewEncoder(w).Encode(body); err != nil {
			log.Printf("write /api/config: %v", err)
		}
	}
}

// standbyMaxMinutes is the install's longest standby, or the built-in one when none is loaded.
func standbyMaxMinutes(cfg config.AppConfig) int {
	if cfg.Standby.MaxMinutes > 0 {
		return cfg.Standby.MaxMinutes
	}
	return config.DefaultStandbyMaxMinutes
}

const (
	contentTypeHeader = "Content-Type"
	jsonContentType   = "application/json"
)

// poolGuardWait is how long a request waits for a platform-database
// connection to free up before the router answers 503.
const poolGuardWait = 2 * time.Second

// requestDeadline bounds ordinary requests, and with them every platform
// database call they make; long-lived routes are exempt (RequestDeadline).
const requestDeadline = 2 * time.Minute

// bodyDeadline is how long a client has to send a whole request body on the routes outside
// longRoutes. It is first in the chain so the connection is still the server's own.
const bodyDeadline = time.Minute

// buildRouter wires the chi router with global middleware and mounts every
// API subtree. The per-subtree mounting is delegated to focused helpers so
// this top-level remains a manifest of which features are exposed.
func buildRouter(cfg config.AppConfig, sqlStore routerStores, store storage.InstanceStore, d *handlerDeps) *chi.Mux {
	r := chi.NewRouter()
	if keys := databaseKeyResolver(sqlStore); keys != nil {
		r.Use(custommw.ResolveDatabaseID(keys, lookuplimit.New(time.Now)))
	}
	r.Use(custommw.BodyDeadline(bodyDeadline))
	r.Use(custommw.RedactQueryParams(accessLogRedactedParams...))
	r.Use(middleware.Logger)
	r.Use(middleware.Recoverer)
	r.Use(custommw.RefuseQueryMethod)
	// The console's hostname and Cloudflare Access fence come before anything
	// that would act on the request (EXC-757).
	r.Use(adminaccess.Gate(adminGate(cfg, d)))
	r.Use(metrics.Middleware)
	r.Use(custommw.SecurityHeaders)
	// A project's own function answers for itself; every other answer given while
	// the platform database broke is "try again".
	r.Use(custommw.ExceptPathPrefix("/functions/v1/", custommw.TryAgainWhenDatabaseBreaks(pgkeepalive.Breaks)))
	// A project's public functions answer CORS from that project's own
	// allowlist (the handler does it); the Studio list is for everything else.
	r.Use(custommw.ExceptPathPrefix("/functions/v1/", custommw.ExceptPathPrefix("/storage/v1/", custommw.CORS(cfg.CORSOrigins))))
	r.Use(custommw.RequireTrustedOriginForCookies(custommw.TrustedOrigins(cfg.StudioURL, cfg.CORSOrigins, cfg.AdminOrigin(), cfg.StudioLocalOrigin)))
	if pool, ok := sqlStore.(interface{ DB() *sql.DB }); ok {
		// An exhausted platform pool answers 503 fast instead of hanging every request.
		r.Use(custommw.PoolGuard(pool.DB().Stats, poolGuardWait))
	}
	r.Use(custommw.EndStreamsOnShutdown(d.streams.Done()))
	r.Use(custommw.RequestDeadline(requestDeadline))
	// Failed access-key attempts spend a shared per-network budget (EXC-763); a valid key spends nothing.
	keyRecorder, _ := d.keyFailureGuard.(auth.FailedKeyRecorder)
	r.Use(auth.ExtractAuthWithServiceAccounts(sqlStore, d.keyFailureGuard, keyRecorder, serviceAccountKeys(sqlStore)))
	// A legacy token learns it is on the way out once access keys are on (EXC-981).
	r.Use(auth.DeprecateLegacyTokens)
	// A service account has no user: every route whose row does not say yes refuses it, and the policy decision
	// answers for the ones that do, before any handler runs.
	r.Use(custommw.ServiceAccountGate(serviceAccountDecider(sqlStore, d)))
	// A site deploy token (EXC-620) reaches only its own site's deploys.
	r.Use(custommw.SiteDeployTokenGate(d.siteDeployTokens, sqlStore))
	// A metrics key (EXC-657) reaches only its own project's metrics endpoint.
	r.Use(custommw.MetricsKeyGate)
	// Capability tokens (the platform's own service principals) are
	// default-deny: mounted here, the gate covers every route including ones
	// added later. Human PATs and sessions pass straight through.
	r.Use(custommw.CapabilityGate)
	// Platform staff without two-step sign-in are held at its enrolment (EXC-990): always on cloud, opt-in on self-host.
	r.Use(auth.RequireStaffSecondStep(cfg.StaffSecondStepRequired(), staffSecondStepReader(sqlStore), publicRoute))
	// the policy decision answers every request before its handler runs, beside the
	// gates below it, which stay: a request must pass both (EXC-979). Off, it is next and nothing more.
	if d.iamEnforce != nil {
		r.Use(d.iamEnforce.Middleware)
	}
	// a refusal names another project only to a caller who may see it (EXC-1059).
	r.Use(custommw.ProjectSight(store, sqlStore))
	// No route reads a body without a limit (EXC-1457). Last, so that the gates above have answered first.
	r.Use(custommw.BoundBody(signedIn))

	// Scrapes come from inside the cluster; the edge never reaches /metrics.
	r.Group(func(r chi.Router) {
		r.Use(custommw.RequireInternalListener)
		handler.RegisterPrometheusHandler(r)
	})

	r.Get("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.Write([]byte("ok"))
	})
	r.Get("/readyz", readyzHandler(d.ready))
	r.Get("/api/config", configForCaller(serveConfig(cfg, d.features)))
	// Cluster CPU and memory, platform-wide tier counts and raw runtime errors
	// are the operator's, not any signed-in customer's.
	r.Get("/api/capacity", auth.RequireAuth(auth.RequirePermission(auth.PermViewAny)(
		http.HandlerFunc(d.capDeps.serveCapacity))).ServeHTTP)

	wireCreateBudget(d)
	mountProvisioningRoutes(r, sqlStore, store, d)
	mountSimpleAuthRoutes(r, sqlStore, store, d, cfg.MySQLCreationOn())
	mountAuthRoutes(r, d, studioSessionsHandler(sqlStore, d))
	mountTrustRoutes(r, d)
	mountHelpBotRoutes(r, d)
	mountOrgAndAdminRoutes(r, cfg, d)
	mountVaultAndSchemaRoutes(r, sqlStore, store, d)
	mountProjectScopedRoutes(r, cfg, sqlStore, store, d)
	mountEmailRoutes(r, d)
	mountRevokedKeys(r, d)
	mountS3GatewayRoutes(r, d)
	mountSSHBastionRoutes(r, d)
	mountMCP(r, cfg, d)

	// Phase 7: /http/* dispatch is mounted BEFORE the bare /{fnId} route so
	// chi's router doesn't treat the literal segment "http" as a function id.
	// A successful invoke is end-user traffic, the strongest "this project is
	// alive" signal the platform sees — so it feeds project_activity too.
	functionsOffered := d.fnHandler.PublicRequireFunctions(cfg.FunctionsAvailable())
	// A public function takes a body from anybody, so what bodies still arriving can hold is bounded.
	bodies := custommw.LimitBodyBytesInProgress(functionBodyRoom, custommw.PerIP)
	r.With(bodies, functionsOffered, custommw.TenantContext, d.activity).HandleFunc("/functions/v1/{projectId}/http/*", d.fnHandler.PublicHttpInvoke)
	r.With(bodies, functionsOffered, custommw.TenantContext, d.activity).HandleFunc("/functions/v1/{projectId}/{fnId}", d.fnHandler.PublicInvoke)
	mountRuntimeCallbacks(r, d)
	return r
}

// signedIn is a request whose credential has been checked: a user, a service account or a platform service.
func signedIn(r *http.Request) bool {
	_, ok := auth.GetPrincipal(r.Context())
	return ok
}

// mountRuntimeCallbacks serves a project's function runtime, authenticated by
// its runtime token and on the internal listener only, so a leaked token is
// no use from the internet.
func mountRuntimeCallbacks(r chi.Router, d *handlerDeps) {
	r.Group(func(r chi.Router) {
		r.Use(custommw.RequireInternalListener)
		// Export metadata the runtime scanned at deploy.
		r.Post("/internal/runtime/functions/{fnId}/metadata", d.fnHandler.ReceiveExportMetadata)
		// ctx.scheduler: recorded as the scheduler's login, which alone writes
		// the platform's scheduler tables (EXC-623).
		r.Post("/internal/runtime/projects/{projectId}/scheduler", d.fnHandler.InternalSchedule)
		// ctx.runQuery/runMutation/runAction invoking a sibling function.
		r.With(d.activity).Post("/internal/invoke/{projectId}/{fnId}", d.fnHandler.InternalInvoke)
	})
}

// mountMCP serves MCP for coding tools (ADR 0037). Each tool is an
// in-process request through r itself, so it meets the same gates as Studio.
func mountMCP(r *chi.Mux, cfg config.AppConfig, d *handlerDeps) {
	settings := mcpSettings(cfg)
	settings.Offered = cfg.Offers
	settings.Confirmations = d.mcpConfirms
	r.With(d.rlAuthed).Handle("/mcp", mcpserver.NewHandler(r, d.mcpAudit, settings))
}

// mountProvisioningRoutes attaches /api/provision and its per-project sub-router.
func mountProvisioningRoutes(r *chi.Mux, sqlStore storage.OrgStore, store storage.InstanceStore, d *handlerDeps) {
	r.Route("/api/provision", func(r chi.Router) {
		r.Use(auth.RequireAuth)
		r.Get("/", d.provHandler.ListInstances)
		// A project-bound PAT may not mint new projects.
		r.With(auth.RequireUnboundCredential, custommw.LimitBody(custommw.DefaultBodyLimit)).Post("/", d.provHandler.Provision)
		r.Post("/estimate", d.provHandler.EstimateCost)

		r.Route("/{projectId}", func(r chi.Router) {
			r.Use(custommw.TenantContext)
			r.Use(projectAccess(store, sqlStore, d)...)
			r.Use(d.rlDataPlane)
			r.Use(d.activity)

			// Org-role tiers on top of membership (Owner⊇Admin⊇Developer⊇Viewer):
			//   reads = any member (Viewer); writes = Developer; credentials +
			//   destructive lifecycle = Admin. Platform admins bypass. (RBAC gate)
			owner := custommw.RequireProjectRole(domain.OrgRoleOwner, store, sqlStore)
			admin := custommw.RequireProjectRole(domain.OrgRoleAdmin, store, sqlStore)
			dev := custommw.RequireProjectRole(domain.OrgRoleDeveloper, store, sqlStore)
			// Every route below that works on the project's database answers
			// 409 for a project created without one (EXC-426).
			db := custommw.RequireProjectDatabase(store)

			// Reads — any member.
			r.Get("/", d.provHandler.GetStatus)
			r.With(dev, auth.RequireWriteCapableForSecrets, db).Get(logsRoute, d.provHandler.GetLogs)
			r.With(db).Get("/maintenance-window", d.provHandler.GetMaintenanceWindow)
			r.With(db).Get("/cluster", d.provHandler.GetClusterSettings)

			// Admin — opting out of the weekly updates or moving their window.
			r.With(admin, db).Put("/maintenance-window", d.provHandler.SetMaintenanceWindow)

			// Owner — turning protection off is what makes a project deletable.
			r.With(owner).Patch("/deletion-protection", d.provHandler.SetDeletionProtection)

			// Admin+ — credentials and destructive lifecycle. Pause/resume stop
			// and restart the tenant workload, so they sit with the lifecycle tier.
			r.With(admin).Delete("/", d.provHandler.Delete)
			r.With(owner).Post("/deletion/cancel", d.provHandler.CancelDeletion)
			r.With(auth.RequireWriteCapableForSecrets, admin, db).Get("/credentials", d.provHandler.GetCredentials)
			r.With(admin, db).Post("/credentials/rotate", d.provHandler.RotateCredentials)
			// Platform staff — which secrets are stored for this project: names, never values. To
			// anyone else the route does not exist (EXC-1070).
			if d.vaultHandler != nil {
				r.With(handler.StaffOnlyOr404, admin).Get(secretsRoute, d.vaultHandler.ListProjectSecretNames)
			}
			// A DocumentDB project's own Mongo users hand out passwords (EXC-427).
			r.With(admin, db).Route("/documentdb/users", d.provHandler.MongoUserRoutes)
			// Sets an existing DocumentDB project up for realtime; may restart a single host's database once (EXC-929).
			r.With(admin, db, d.schemaHandler.AnnounceSchemaChange).Post("/documentdb/realtime", d.provHandler.EnableDocumentDBRealtime)
			// The collections the engine serves a DocumentDB project's documents from (EXC-930).
			r.With(db).Route("/documentdb/collections", func(c chi.Router) {
				d.provHandler.SplitDocumentCollectionRoutes(c, c.With(admin))
			})
			// Who reads a live collection is a rule change, so it takes the rules' role (EXC-1372).
			r.With(dev, db).Route("/documentdb/collections/{collection}/readers", d.provHandler.DocumentReaderRoutes)
			r.With(dev, db).Get("/documentdb/live-check", d.provHandler.GetDocumentLiveCheck)
			r.With(admin).Post("/backups/purge", d.provHandler.PurgeBackups)
			// Pausing stops the database; a project without one has nothing to pause.
			r.With(admin, db).Post("/pause", d.provHandler.Pause)
			r.With(admin, db).Post("/resume", d.provHandler.Resume)
			r.With(admin, db).Post("/upgrade", d.provHandler.UpgradeMinorVersion)
			// Any member reads where a major upgrade stands; Admin+ starts one (EXC-668).
			if d.majorUpgradeHandler != nil {
				r.With(db).Route("/major-upgrade", func(r chi.Router) {
					r.Get("/", d.majorUpgradeHandler.Status)
					r.With(admin).Post("/", d.majorUpgradeHandler.Start)
				})
			}
			// Admin+ — resizing, re-tiering and tuning a running database (EXC-492).
			r.With(admin, db).Post("/storage", d.provHandler.ResizeStorage)
			r.With(admin, db).Post("/tier", d.provHandler.ChangeTier)
			// Admin+ — how many copies the database runs, behind dbha or planbudget (EXC-952); the service refuses it while neither charges.
			r.With(admin, db).Put("/copies", d.provHandler.SetCopies)
			// Admin+ — serverless or always-on; the service refuses it where databases cannot sleep and wake (EXC-996).
			r.With(admin, db).Put("/serverless", d.provHandler.SetServerless)
			// The engine wakes a sleeping serverless database it cannot connect to; mounted only where one can sleep.
			if d.projectWakeHandler != nil {
				r.With(dev, db).Post("/wake", d.projectWakeHandler.Wake)
			}
			// Admin+ — the read-only login of a project made before it existed; the password is shown once (EXC-955).
			r.With(admin, db).Post("/read-login", d.provHandler.CreateReaderLogin)
			// Read replicas (EXC-956): any member lists them, Admin+ of the source's org makes one, never a project-bound token; no builder is wired yet, so a create answers 503.
			r.With(db).Route("/replicas", func(r chi.Router) { d.replicaHandler.Routes(r, auth.RequireUnboundCredential, admin) })
			r.With(admin, db).Put("/parameters", d.provHandler.TuneParameters)
			// Admin+ — adding the database to a project created without one;
			// it creates a cluster the same way creating a project does.
			r.With(admin).Post("/database", d.provHandler.AddDatabase)
			// Admin+ — building the database of a failed, rolled-back project again (EXC-762).
			r.With(admin, db).Post("/retry", d.provHandler.RetryFailed)

			// Read-only subtrees — any member.
			r.With(db).Route("/metrics", func(r chi.Router) { d.metricsHandler.Routes(r) })
			r.With(db).Route("/performance", func(r chi.Router) { d.perfHandler.Routes(r) })
			// Slow queries (EXC-654): reads any member, reset Developer+, and
			// Admin+ turns statistics on, which restarts a Postgres database.
			r.With(db).Route("/slow-queries", func(r chi.Router) {
				r.Get("/", d.queryStatsHandler.List)
				r.With(dev).Post("/reset", d.queryStatsHandler.Reset)
				r.With(admin).Post("/enable", d.queryStatsHandler.Enable)
			})

			// Why a query is slow (EXC-739), behind queryactivity: reading the sessions is open to any member as
			// slow queries are, cancelling one needs Developer.
			r.With(db).Route("/activity", func(r chi.Router) {
				r.Get("/", d.queryStatsHandler.Activity)
				r.With(dev).Post("/cancel", d.queryStatsHandler.Cancel)
			})

			// Request charts (EXC-656): any member reads them.
			if d.requestMetricsHandler != nil {
				r.With(db).Get("/requests", d.requestMetricsHandler.Charts)
			}

			// Developer+ subtrees — schema/data-plane authoring.
			r.Group(func(r chi.Router) {
				r.Use(dev)
				r.Use(db)
				r.Route("/audit", func(r chi.Router) { d.auditHandler.Routes(r, admin) })
				r.Route("/migrations", func(r chi.Router) { d.migrationHandler.Routes(r) })
				r.Route("/permissions", d.permissionHandler.PermissionRoutes)
				r.Route("/tracked-functions", d.permissionHandler.TrackedFunctionRoutes)
				r.Route("/function-permissions", d.permissionHandler.FunctionPermissionRoutes)
				r.Get("/advisors", d.advisorsHandler.Get)
			})

			// Admin+ — copying the database into a new project (EXC-667). The
			// flag is asked first so the route is unmounted, not forbidden, while off.
			r.With(auth.RequireUnboundCredential, admin, db).Post("/backup/copy", d.backupHandler.Copy)

			// Admin+ subtrees — backup/restore and full-DB snapshots (dump +
			// restore are destructive/exfil; kept Admin-only as the safe default).
			r.Group(func(r chi.Router) {
				r.Use(admin)
				r.Use(db)
				r.Route("/backup", func(r chi.Router) { d.backupHandler.Routes(r) })
				r.Route("/snapshot", func(r chi.Router) {
					// The GET export is a whole-database dump: it hands out the data, so a
					// write-less token is refused, and a cookie GET needs a trusted Origin or Referer.
					r.Use(auth.RequireWriteCapableForSecrets, custommw.RequireTrustedOriginForCookieGet(d.trustedOrigins))
					d.snapshotHandler.Routes(r)
				})
			})
		})
	})
}

// mountTrustRoutes serves the verify-with-GitHub card's API. The flag goes
// first, so while it is off these answer as never mounted.
func mountTrustRoutes(r *chi.Mux, d *handlerDeps) {
	if d.trustVerifyHandler == nil {
		return
	}
	r.Route("/api/trust", func(r chi.Router) {
		r.Use(features.Require(d.features, features.LimitedTrial))
		r.Use(auth.RequireAuth)
		r.Use(auth.RequireSessionCredential)
		r.Use(d.rlTrustVerify)
		d.trustVerifyHandler.Routes(r)
	})
}

// mountHelpBotRoutes is Studio's help assistant, for a signed-in session only (EXC-1190).
func mountHelpBotRoutes(r chi.Router, d *handlerDeps) {
	if d.helpBotHandler == nil {
		return
	}
	r.With(auth.RequireAuth, auth.RequireSessionCredential).Post("/api/help/ask", d.helpBotHandler.Ask)
}

// statusReadsPerMinute is the anonymous status reads one network may make per minute: a page load
// makes one or two, and the wizard polls every 5 s, so a shared office address stays under it.
const statusReadsPerMinute = 120

// tokenCreateBudget is how many personal access tokens one user may mint per
// hour. Install scripts mint two; nobody legitimately needs more than a few.
const tokenCreateBudget = 20

// accessKeyFailureBudget is how many failed access-key attempts one network may
// make per minute before further failures answer 429. A valid key is not counted.
const accessKeyFailureBudget = 30

// Refused access keys are audited within a budget per stored key, and per network and
// overall for the rest, per minute, so a flood fills at most a row a second of the audit
// table and cannot use up the rows of a real key (EXC-981).
const (
	keyFailureAuditPerKey     = 5
	keyFailureAuditPerNetwork = 5
	keyFailureAuditOverall    = 60
)

// keyFailures is the failure budget and the failure audit of refused access keys.
type keyFailures struct {
	*auth.KeyFailureGuard
	*auth.FailedKeyAuditor
}

func newKeyFailures(cfg config.AppConfig, audit auth.AuditSink, counter ratelimit.Counter) *keyFailures {
	return &keyFailures{
		KeyFailureGuard:  auth.NewKeyFailureGuard(counter, accessKeyFailureBudget, auth.KeyFailureWindow),
		FailedKeyAuditor: auth.NewFailedKeyAuditor(audit, counter, keyFailureAuditPerKey, keyFailureAuditPerNetwork, keyFailureAuditOverall, auth.KeyFailureWindow),
	}
}

// providerSignInBudget is how many starts and callbacks of a provider sign-in one network may
// make per minute: an office of fifty needs a hundred (EXC-1419).
const providerSignInBudget = 200

func newProviderSignInLimiter(counter ratelimit.Counter) func(http.Handler) http.Handler {
	return sharedLimit(counter, "provider-signin", custommw.PerIP, providerSignInBudget, time.Minute)
}

func newTokenCreateLimiter(counter ratelimit.Counter) func(http.Handler) http.Handler {
	return sharedLimit(counter, "token-create", custommw.PerUser, tokenCreateBudget, time.Hour)
}

// sharedLimit is an abuse limit every replica spends from together. A counter that cannot be
// read refuses the request.
func sharedLimit(counter ratelimit.Counter, scope string, key custommw.KeyFunc, limit int, window time.Duration) func(http.Handler) http.Handler {
	return custommw.SharedRateLimit(key, ratelimit.NewLimiter(counter, scope, limit, window))
}
