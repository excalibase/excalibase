package main

import (
	"net/http"

	custommw "github.com/excalibase/provisioning-poc/internal/middleware"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/handler"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/go-chi/chi/v5"
)

// mountVaultAndSchemaRoutes mounts the optional vault routes and /api/schema.
// The schema surface is project-scoped: {projectId} is bound at the mount so
// RequireProjectAccess runs with it in scope (EXC-349). Binding the guard one
// level higher — before {projectId} exists — would make it a silent no-op and
// let any authenticated studio user read/modify any tenant's database.
func mountVaultAndSchemaRoutes(r *chi.Mux, sqlStore storage.OrgStore, store storage.InstanceStore, d *handlerDeps) {
	if d.vaultHandler != nil {
		r.Route("/api/vault", func(r chi.Router) { d.vaultHandler.Routes(r) })
	}
	r.Route("/api/schema/{projectId}", func(r chi.Router) {
		r.Use(auth.RequireAuth)
		r.Use(custommw.TenantContext)
		r.Use(projectAccess(store, sqlStore, d)...)
		// Viewers may browse (GET); DDL / /query / row writes require Developer+ (RBAC gate).
		r.Use(custommw.RequireProjectRoleForWrites(domain.OrgRoleDeveloper, store, sqlStore))
		r.Use(custommw.RequireProjectDatabase(store))
		// A SQL check runs nothing: it announces no schema change and is no project activity.
		r.With(custommw.LimitBody(custommw.SchemaBodyLimit), d.schemaHandler.RequireValidSchema).Post("/check", d.schemaHandler.CheckSQL)
		r.With(custommw.LimitBody(custommw.SchemaBodyLimit), d.schemaHandler.RequireValidSchema).Post("/api-impact", d.schemaHandler.APIImpact)
		// A plan for one statement (EXC-739), behind queryactivity; planned as the SQL editor's own role.
		r.With(custommw.LimitBody(custommw.SchemaBodyLimit), d.schemaHandler.RequireValidSchema).Post("/explain", d.schemaHandler.ExplainQuery)
		r.Group(func(r chi.Router) {
			r.Use(d.activity)
			mountBackfills(r, d.backfillHandler, store, sqlStore)
			mountSchemaRoutes(r, sqlStore, store, d)
		})
	})
}

func mountSchemaRoutes(r chi.Router, sqlStore storage.OrgStore, store storage.InstanceStore, d *handlerDeps) {
	// A preview writes nothing, so it announces no schema change.
	r.Post("/import/preview", d.tableImportHandler.Preview)
	r.Get("/import/limits", d.tableImportHandler.Limits)
	// A run names the table and the rows it refused, so reading one takes the rung that imports.
	developer := r.With(custommw.RequireProjectRole(domain.OrgRoleDeveloper, store, sqlStore))
	developer.Get("/import/runs", d.tableImportHandler.ListRuns)
	developer.Get("/import/runs/{runId}", d.tableImportHandler.GetRun)
	// Read-only SQL is a GET, so a read-only token reaches it, but only on
	// the rung that may run SQL at all.
	// It serves MCP's run_sql.
	r.With(custommw.RequireProjectRole(domain.OrgRoleDeveloper, store, sqlStore)).
		Get("/query", d.schemaHandler.ExecuteReadOnlyQuery)
	r.Group(func(r chi.Router) {
		// An oversized body is refused before anything is announced.
		r.Use(custommw.LimitBody(custommw.SchemaBodyLimit))
		r.Use(d.schemaHandler.RestorePublicSchema)
		r.Use(d.schemaHandler.AnnounceSchemaChange)
		d.schemaHandler.RoutesInner(r)
	})
	r.Group(func(r chi.Router) {
		// The import keeps its own, larger upload limit.
		r.Use(d.schemaHandler.RestorePublicSchema)
		r.Use(d.schemaHandler.AnnounceSchemaChange)
		r.Post("/import", d.tableImportHandler.Import)
	})
}

// mountFunctionRoutes mounts the edge functions of a project.
func mountFunctionRoutes(r *chi.Mux, cfg config.AppConfig, sqlStore storage.OrgStore, store storage.InstanceStore, d *handlerDeps) {
	r.Route("/api/projects/{projectId}/functions", func(r chi.Router) {
		r.Use(custommw.TenantContext)
		r.Use(auth.RequireAuth)
		r.Use(projectAccess(store, sqlStore, d)...)
		r.Use(handler.RefuseWorkloadsOnReplica(d.containerReplicas))
		r.Use(custommw.RequireFunctions(cfg.FunctionsAvailable()))
		r.Use(d.activity)
		// Edge functions are a tenant-developer feature (author + deploy via
		// Studio), so gate on ORG role, not platform perms — a normal developer
		// holds no platform perm and was previously locked out. Reads = any
		// member; deploy / secrets / invoke = Developer+. (End-users run
		// functions via the public /functions/v1 path, not here.)
		dev := custommw.RequireProjectRole(domain.OrgRoleDeveloper, store, sqlStore)
		r.Get("/", d.fnHandler.List)
		r.Get("/_metadata", d.fnHandler.ListExportMetadata)
		r.Get("/runtime/status", d.fnHandler.RuntimeStatus)
		// A deploy makes no tables any more (EXC-1556); it is still announced, as every deploy was.
		r.With(dev, d.schemaHandler.AnnounceSchemaChange).Post("/", d.fnHandler.Create)
		// Function secrets can hold API keys — Developer+ to read or write.
		r.With(dev).Get(secretsRoute, d.fnHandler.ListSecrets)
		r.With(dev, custommw.LimitBody(custommw.DefaultBodyLimit)).Post(secretsRoute, d.fnHandler.SetSecret)
		r.With(dev).Delete("/secrets/{key}", d.fnHandler.DeleteSecret)
		// Outbound allowlist: it changes what deployed code can reach, so it
		// carries the same Developer+ gate as a deploy (EXC-348).
		r.With(dev).Get("/egress", d.fnHandler.GetEgress)
		r.With(dev).Put("/egress", d.fnHandler.PutEgress)
		r.Route("/{fnId}", func(r chi.Router) {
			r.Get("/", d.fnHandler.Get)
			r.With(dev).Delete("/", d.fnHandler.Delete)
			r.With(dev).Post("/invoke", d.fnHandler.Invoke)
			r.With(dev, auth.RequireWriteCapableForSecrets).Get(logsRoute, d.fnHandler.Logs)
		})
	})
}

// mountAppNetworkAndVariables mounts the private network between a project's apps and its shared variables, where
// their handlers are wired.
func mountAppNetworkAndVariables(r *chi.Mux, sqlStore storage.OrgStore, store storage.InstanceStore, d *handlerDeps) {
	// Private network between the project's apps (EXC-524): any member
	// reads it; opening app-to-app traffic is an admin decision.
	if d.appNetworkHandler != nil {
		r.Route("/api/projects/{projectId}/app-network", func(r chi.Router) {
			r.Use(custommw.TenantContext)
			r.Use(auth.RequireAuth)
			r.Use(projectAccess(store, sqlStore, d)...)
			r.Use(custommw.RequireProjectRoleForWrites(domain.OrgRoleAdmin, store, sqlStore))
			r.Use(d.activity)
			d.appNetworkHandler.Routes(r)
		})
	}
	// Shared variables (EXC-868): any member lists the names; a value is read and written by a
	// Developer or above, which the handler and the route table's rows enforce.
	if d.sharedVariablesHandler != nil {
		r.Route("/api/projects/{projectId}/shared-variables", func(r chi.Router) {
			r.Use(custommw.TenantContext)
			r.Use(auth.RequireAuth)
			r.Use(projectAccess(store, sqlStore, d)...)
			r.Use(custommw.RequireProjectRoleForWrites(domain.OrgRoleDeveloper, store, sqlStore))
			r.Use(d.activity)
			d.sharedVariablesHandler.Routes(r)
		})
	}
}

// mountProjectScopedRoutes mounts every /api/projects/{projectId}/* subtree.
func mountProjectScopedRoutes(r *chi.Mux, cfg config.AppConfig, sqlStore storage.OrgStore, store storage.InstanceStore, d *handlerDeps) {
	mountFunctionRoutes(r, cfg, sqlStore, store, d)
	// Customer applications (EXC-378): unmounted, so 404, until the hosting
	// epic (EXC-377) is done. Reads = any member; writes = Developer+.
	if cfg.AppHostingEnabled {
		r.Route("/api/projects/{projectId}/apps", func(r chi.Router) {
			r.Use(custommw.TenantContext)
			r.Use(auth.RequireAuth)
			r.Use(projectAccess(store, sqlStore, d)...)
			r.Use(d.activity)
			r.Use(handler.RefuseWorkloadsOnReplica(d.containerReplicas))
			dev := custommw.RequireProjectRole(domain.OrgRoleDeveloper, store, sqlStore)
			r.Get("/", d.appHandler.List)
			r.With(dev).Post("/", d.appHandler.Create)
			r.Route("/{appId}", func(r chi.Router) {
				// A pull request preview's own app is the platform's: no route under here reaches it (EXC-660).
				r.Use(d.appHandler.HidePreviewApps())
				r.Get("/", d.appHandler.Get)
				r.With(dev).Patch("/", d.appHandler.Update)
				r.With(dev).Delete("/", d.appDeployHandler.Delete)
				r.With(dev).Post("/pause", d.appDeployHandler.Pause)
				r.With(dev).Post("/resume", d.appDeployHandler.Resume)
				r.With(dev).Post("/disk", d.appDeployHandler.ResizeDisk)
				r.With(dev).Get("/disk", d.appDeployHandler.DiskStatus)
				r.With(dev).Post("/deploy", d.appDeployHandler.Deploy)
				r.Get("/deploys", d.appDeployHandler.ListDeploys)
				// What CI polls (EXC-543).
				r.Get("/deploys/{deployId}", d.appDeployHandler.GetDeploy)
				r.With(dev, auth.RequireWriteCapableForSecrets).Get(logsRoute, d.appLogHandler.Logs)
				mountDeployRollbackRoutes(r, sqlStore, d, dev)
				r.With(dev).Put("/secrets/{name}", d.appSecretHandler.Set)
				// Git builds of apps (EXC-547); a connection can always be removed.
				d.siteBuilds.apps.Routes(r, dev)
				// Previews of apps (EXC-660).
				d.siteBuilds.apps.PreviewRoutes(r, dev, custommw.RequireProjectRole(domain.OrgRoleAdmin, store, sqlStore))
				if d.appDomainHandler != nil {
					r.Get("/certificate", d.appDomainHandler.HostCertificate)
					r.Route("/domains", func(r chi.Router) {
						r.Get("/", d.appDomainHandler.List)
						r.With(dev).Post("/", d.appDomainHandler.Add)
						r.With(dev).Post("/{domainId}/verify", d.appDomainHandler.Verify)
						r.With(dev).Delete("/{domainId}", d.appDomainHandler.Remove)
					})
				}
			})
		})
		mountAppNetworkAndVariables(r, sqlStore, store, d)
		// Templates (EXC-526): any member reads them; deploy is Developer+, and
		// the handler asks for Admin+ when the deploy opens the private network.
		r.Route("/api/projects/{projectId}/app-templates", func(r chi.Router) {
			r.Use(custommw.TenantContext)
			r.Use(auth.RequireAuth)
			r.Use(projectAccess(store, sqlStore, d)...)
			r.Use(d.activity)
			r.Use(handler.RefuseWorkloadsOnReplica(d.containerReplicas))
			d.appTemplateHandler.ReadRoutes(r)
			r.With(custommw.RequireProjectRole(domain.OrgRoleDeveloper, store, sqlStore)).
				Post("/{templateId}/deploy", d.appTemplateHandler.Deploy)
		})
		r.Route("/api/projects/{projectId}/registry-credentials", func(r chi.Router) {
			r.Use(custommw.TenantContext)
			r.Use(auth.RequireAuth)
			r.Use(projectAccess(store, sqlStore, d)...)
			r.Use(d.activity)
			dev := custommw.RequireProjectRole(domain.OrgRoleDeveloper, store, sqlStore)
			r.Get("/", d.registryCredHandler.List)
			r.With(dev).Put("/{registry}", d.registryCredHandler.Set)
			r.With(dev).Delete("/{registry}", d.registryCredHandler.Remove)
		})
	}
	// Sites (EXC-353): mounted on every install so callers learn it is not
	// available here; reads = any member, writes = Developer+.
	r.Route("/api/projects/{projectId}/sites", func(r chi.Router) {
		r.Use(custommw.TenantContext)
		r.Use(auth.RequireAuth)
		r.Use(projectAccess(store, sqlStore, d)...)
		r.Use(d.activity)
		r.Use(handler.RefuseWorkloadsOnReplica(d.containerReplicas))
		d.siteHandler.Routes(r, custommw.RequireProjectRole(domain.OrgRoleDeveloper, store, sqlStore))
		d.siteBuilds.handler.Routes(r, custommw.RequireProjectRole(domain.OrgRoleDeveloper, store, sqlStore))
		// Previews (EXC-660) ship dark behind sitepreviews.
		d.siteBuilds.handler.PreviewRoutes(r,
			custommw.RequireProjectRole(domain.OrgRoleDeveloper, store, sqlStore), custommw.RequireProjectRole(domain.OrgRoleAdmin, store, sqlStore))
	})
	// The git host's webhook and sign-in callback (EXC-354): a signature or a single-use state is the credential.
	r.With(siteGitWebhookRate).Route("/api/sites/github", d.siteBuilds.handler.PublicRoutes)
	r.Route("/api/projects/{projectId}/schema", func(r chi.Router) {
		r.Use(custommw.TenantContext)
		r.Use(auth.RequireAuth)
		r.Use(projectAccess(store, sqlStore, d)...)
		r.Use(d.activity)
		r.With(custommw.RequireProjectRole(domain.OrgRoleDeveloper, store, sqlStore), custommw.RequireProjectDatabase(store), d.schemaHandler.AnnounceSchemaChange).Post("/apply", d.fnHandler.ApplySchemaFromStore)
	})
	// What the caller may do on the project, for tools that confirm before a delete (EXC-824).
	r.Route("/api/projects/{projectId}/access", func(r chi.Router) {
		r.Use(custommw.TenantContext)
		r.Use(auth.RequireAuth)
		r.Use(projectAccess(store, sqlStore, d)...)
		r.Get("/", handler.ProjectRightsHandler{}.Get)
	})
	r.Route("/api/projects/{projectId}/info", func(r chi.Router) {
		r.Use(custommw.TenantContext)
		r.Use(auth.RequireAuth)
		r.Use(projectAccess(store, sqlStore, d)...)
		r.Use(d.activity)
		r.Get("/", d.provHandler.GetProjectInfo)
	})
	// Browser-origin allowlist (EXC-23): it decides which web apps may call
	// the project's data plane, so reads and writes carry the same Developer+
	// gate as the other data-plane authoring surfaces.
	// SDK api keys (EXC-10): any member sees prefixes; a publishable key is
	// Developer+, a secret (service-role) key is Admin. The browser never holds the credential auth
	// is called with.
	r.Route("/api/projects/{projectId}/sdk-keys", func(r chi.Router) {
		r.Use(custommw.TenantContext)
		r.Use(auth.RequireAuth)
		r.Use(projectAccess(store, sqlStore, d)...)
		r.Use(custommw.RequireProjectRoleForWrites(domain.OrgRoleDeveloper, store, sqlStore))
		// The sign-in service does not know a project without a database (EXC-1253).
		r.Use(custommw.RequireProjectDatabase(store))
		d.sdkKeysHandler.Routes(r) // a secret (service-role) key is Admin-only, checked in Create
	})
	mountMetricsEndpoint(r, sqlStore, store, d)
	mountProjectContainers(r, sqlStore, store, d)
	mountContainerProjects(r, sqlStore, store, d)
	mountLogDrains(r, sqlStore, store, d)
	mountDatabaseDoors(r, sqlStore, store, d)
	mountRegistryToken(r, d)
	mountInternalRegistry(r, sqlStore, store, d)
	mountAuthProviders(r, sqlStore, store, d)
	mountAuthHooks(r, sqlStore, store, d)
	// What AI coding tools did in the project through MCP (EXC-544).
	r.Route("/api/projects/{projectId}/ai-activity", func(r chi.Router) {
		r.Use(custommw.TenantContext)
		r.Use(auth.RequireAuth)
		r.Use(projectAccess(store, sqlStore, d)...)
		r.Use(custommw.RequireProjectRole(domain.OrgRoleDeveloper, store, sqlStore))
		d.aiActivityHandler.Routes(r)
	})
	// End users and their roles (EXC-370): who a project's app users run as
	// is a project admin's decision, and every change is audited.
	r.Route("/api/projects/{projectId}/end-users", func(r chi.Router) {
		endUserAdmin := func(r chi.Router) {
			r.Use(custommw.TenantContext)
			r.Use(auth.RequireAuth)
			r.Use(projectAccess(store, sqlStore, d)...)
			r.Use(custommw.RequireProjectRole(domain.OrgRoleAdmin, store, sqlStore))
			// End users are the sign-in service's, as SDK keys are (EXC-1253).
			r.Use(custommw.RequireProjectDatabase(store))
			r.Use(d.activity)
		}
		r.Group(func(r chi.Router) {
			endUserAdmin(r)
			d.endUsersHandler.Routes(r)
		})
		// One user's details, metadata and deletion (EXC-662); the flag goes
		// first so that while it is off these answer as never mounted.
		r.Group(func(r chi.Router) {

			endUserAdmin(r)
			d.endUsersHandler.AccountRoutes(r)
		})
		// An end user's MFA reset (EXC-662), unmounted while authmfa is off.
		r.Group(func(r chi.Router) {

			endUserAdmin(r)
			d.endUsersHandler.FactorRoutes(r)
		})
	})
	r.Route("/api/projects/{projectId}/cors", func(r chi.Router) {
		r.Use(custommw.TenantContext)
		r.Use(auth.RequireAuth)
		r.Use(projectAccess(store, sqlStore, d)...)
		r.Use(custommw.RequireProjectRole(domain.OrgRoleDeveloper, store, sqlStore))
		r.Use(d.activity)
		r.Get("/", d.provHandler.GetCors)
		r.Put("/", d.provHandler.PutCors)
		r.Post("/origins", d.provHandler.AddCorsOrigin)
		r.Delete("/origins", d.provHandler.RemoveCorsOrigin)
	})
	// Public database endpoint (EXC-410): reads report the host, port and
	// cluster CA a client needs to connect and verify, so Developer+ can
	// see them; opening the database to the internet is an admin decision,
	// so writes carry the Admin gate.
	r.Route("/api/projects/{projectId}/db-endpoint", func(r chi.Router) {
		r.Use(custommw.TenantContext)
		r.Use(auth.RequireAuth)
		r.Use(projectAccess(store, sqlStore, d)...)
		r.Use(custommw.RequireProjectRole(domain.OrgRoleDeveloper, store, sqlStore))
		endpointWrites := []func(http.Handler) http.Handler{
			custommw.RequireProjectRoleForWrites(domain.OrgRoleAdmin, store, sqlStore),
			custommw.RequireProjectDatabase(store),
			d.activity,
		}
		r.With(endpointWrites...).Get("/", d.provHandler.GetDBEndpoint)
		r.With(endpointWrites...).Put("/", d.provHandler.PutDBEndpoint)
		// Who may reach the public port (EXC-665).
		r.With(endpointWrites...).
			Route("/allowed-sources", d.allowListRoutes())
		// Blocked addresses (EXC-923); unmounted where the datapath cannot render them.
		if d.bansOffered {
			r.With(endpointWrites...).Route("/bans", d.bansRoutes())
		}
	})
	// Auth settings (EXC-367): requireEmailVerification + siteUrl feed the
	// auth service's signup/redirect behavior, so reads and writes carry the
	// same Developer+ gate as the other data-plane authoring surfaces.
	r.Route("/api/projects/{projectId}/auth-settings", func(r chi.Router) {
		r.Group(func(r chi.Router) {
			r.Use(custommw.TenantContext)
			r.Use(auth.RequireAuth)
			r.Use(projectAccess(store, sqlStore, d)...)
			r.Use(custommw.RequireProjectRole(domain.OrgRoleDeveloper, store, sqlStore))
			// With end-user sign-in on, these settings decide where sign-in codes go (EXC-662).
			r.Use(
				custommw.RequireProjectRoleForWrites(domain.OrgRoleAdmin, store, sqlStore))
			r.Use(d.activity)
			r.Get("/", d.provHandler.GetAuthSettings)
			r.Put("/", d.provHandler.PutAuthSettings)
		})
		// The guest Turnstile secret (EXC-662): Admin-only, written to the vault;
		// the flag goes first so that while it is off these answer as never mounted.
		r.Group(func(r chi.Router) {

			r.Use(custommw.TenantContext)
			r.Use(auth.RequireAuth)
			r.Use(projectAccess(store, sqlStore, d)...)
			r.Use(custommw.RequireProjectRole(domain.OrgRoleAdmin, store, sqlStore))
			r.Use(d.activity)
			r.Put("/guest-captcha", d.provHandler.PutGuestCaptcha)
			r.Delete("/guest-captcha", d.provHandler.DeleteGuestCaptcha)
		})
		// The end-user MFA switch (EXC-662): Admin-only, as the switch decides
		// whether enrolled factors are asked for at all.
		r.Group(func(r chi.Router) {

			r.Use(custommw.TenantContext)
			r.Use(auth.RequireAuth)
			r.Use(projectAccess(store, sqlStore, d)...)
			r.Use(custommw.RequireProjectRole(domain.OrgRoleAdmin, store, sqlStore))
			r.Use(d.activity)
			r.Put("/mfa", d.provHandler.PutAuthMFA)
		})
	})
	r.Route("/api/projects/{projectId}/realtime", func(r chi.Router) {
		r.Use(custommw.TenantContext)
		r.Use(auth.RequireAuth)
		r.Use(projectAccess(store, sqlStore, d)...)
		// Listing the published tables is a read any member may make; enabling
		// or disabling one alters the database publication, so it sits on the
		// same Developer+ rung as every other data-plane authoring surface. The
		// mount enforced membership and nothing else, which let a Viewer call
		// /disable-all (EXC-395).
		r.Use(custommw.RequireProjectRoleForWrites(domain.OrgRoleDeveloper, store, sqlStore))
		r.Use(custommw.RequireProjectDatabase(store))
		r.Use(d.activity)
		r.Group(func(r chi.Router) {
			// The engine keeps which tables are live with the schema it caches (EXC-1525).
			r.Use(d.schemaHandler.AnnounceSchemaChange)
			d.realtimeHandler.Routes(r)
		})
	})
	// Studio's DocumentDB document browser: reading collections, documents
	// and indexes is open to any member; every write is Developer+, the rung
	// the rest of the data plane uses.
	if d.documentsHandler != nil {
		r.Route("/api/projects/{projectId}/documentdb", func(r chi.Router) {
			r.Use(custommw.TenantContext)
			r.Use(auth.RequireAuth)
			r.Use(projectAccess(store, sqlStore, d)...)
			r.Use(custommw.RequireProjectRoleForWrites(domain.OrgRoleDeveloper, store, sqlStore))
			r.Use(custommw.RequireProjectDatabase(store))
			r.Use(d.activity)
			d.documentsHandler.Routes(r, d.schemaHandler.AnnounceSchemaChange)
		})
	}
	if d.storageHandler != nil {
		r.Route("/api/projects/{projectId}/storage", func(r chi.Router) {
			r.Use(custommw.TenantContext)
			r.Use(auth.RequireAuth)
			r.Use(projectAccess(store, sqlStore, d)...)
			// Listing buckets and objects and minting a download URL are reads
			// any member may make; creating or dropping a bucket, uploading,
			// confirming and deleting objects change what the project stores,
			// so they carry the Developer+ gate the rest of the data plane
			// does. The mount enforced membership and nothing else, which let a
			// Viewer delete a bucket and everything in it (EXC-395).
			r.Use(custommw.RequireProjectRoleForWrites(domain.OrgRoleDeveloper, store, sqlStore))
			r.Use(d.activity)
			d.storageHandler.Routes(r)
			r.Put("/buckets/{bucket}/access", d.storageHandler.UpdateBucketAccess)
			if d.s3KeysHandler != nil {
				// An S3 key is a credential: minting or revoking one is Admin
				// work, as it is for every other project credential.
				r.With(
					handler.RequireAccessKeyCreator()).Group(d.s3KeysHandler.Routes)
			}
		})
		mountAppStorage(r, sqlStore, store, d)
		// The public object path is anonymous, so it sits outside the
		// project-access gate and carries the rule itself: no downloads are
		// signed for a project the platform must not serve (EXC-401).
		r.Group(func(r chi.Router) {
			d.storageHandler.PublicRoutes(r, custommw.RequireServableProjectRefusing(store, handler.RefuseLink, d.orgGuard))
		})
		// ctx.storage from a project's runtime: its runtime token, no user
		// JWT, and the internal listener only.
		r.With(custommw.RequireInternalListener).Group(d.storageHandler.InternalRoutes)
	}
}
