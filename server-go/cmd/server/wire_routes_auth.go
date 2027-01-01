package main

import (
	"time"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"

	"github.com/excalibase/provisioning-poc/internal/handler"
	custommw "github.com/excalibase/provisioning-poc/internal/middleware"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/go-chi/chi/v5"
)

// mountSimpleAuthRoutes mounts the small auth-gated subtrees (alerts, setup, parameter groups).
func mountSimpleAuthRoutes(r *chi.Mux, sqlStore storage.OrgStore, store storage.InstanceStore, d *handlerDeps, mysqlServed bool) {
	// Read-only tier specs for any authenticated user (the provision page tier
	// selector). Editing stays admin-only under /api/admin/tiers.
	r.Route("/api/tiers", func(r chi.Router) {
		r.Use(auth.RequireAuth)
		r.Get("/", d.tierHandler.List)
	})
	// The PostgreSQL image catalogue, read-only, for the create-project form's
	// version picker and its DocumentDB option. It is served rather than
	// duplicated in the client because both the supported set and the
	// DocumentDB rule move when the catalogue moves.
	r.Route("/api/postgres", func(r chi.Router) {
		r.Use(auth.RequireAuth)
		d.pgCatalogHandler.Routes(r)
	})
	// The MySQL versions a project may be created on (ADR 0041).
	r.Route("/api/mysql", func(r chi.Router) {
		r.Use(auth.RequireAuth, requireMySQLServed(mysqlServed))
		handler.NewMySQLCatalogHandler().Routes(r)
	})
	r.Route("/api/alerts", func(r chi.Router) {
		r.Use(auth.RequireAuth)
		d.alertHandler.Routes(r)
		// The per-project read names a tenant: bind it to the caller like every
		// other project route, under the segment where {projectId} exists.
		r.Route("/project/{projectId}", func(r chi.Router) {
			r.Use(custommw.TenantContext)
			r.Use(projectAccess(store, sqlStore, d)...)
			d.alertHandler.ProjectRoutes(r)
		})
	})
	// /status is unauthenticated (the installer polls it before any credential
	// exists), so RequireAuth sits on the install route inside Routes instead
	// of on the whole subtree, and the per-IP limiter carries the poll.
	r.Route("/api/setup", func(r chi.Router) {
		d.setupHandler.Routes(r, d.rlStatus)
	})
	r.Route("/api/parameter-groups", func(r chi.Router) {
		r.Use(auth.RequireAuth)
		r.Use(auth.RequireUnrestrictedCredentialForWrites)
		d.pgHandler.Routes(r)
	})
}

// What one address may have open at sign-in: as many as its places in the password
// line, each with this long to send its body (EXC-1419).
const (
	signInsInProgressPerAddress = 200
	signInBodyTime              = 10 * time.Second
)

// mountAuthRoutes mounts /api/auth (mixed public + authed).
func mountAuthRoutes(r *chi.Mux, d *handlerDeps, sessions *handler.StudioSessionsHandler) {
	r.Route("/api/auth", func(r chi.Router) {
		authBody := custommw.LimitBody(custommw.AuthBodyLimit)
		r.With(d.rlUnauth, authBody).Post("/register", d.authHandler.Register)
		// Sign-in has no limit on all requests per address: the handler counts wrong passwords only (EXC-1419).
		// Bodies are bounded in time and number before one is read.
		held := custommw.LimitBodiesInProgress(signInsInProgressPerAddress, custommw.PerIP)
		r.With(custommw.BodyDeadline(signInBodyTime), held, authBody).Post("/login", d.authHandler.Login)
		r.With(d.rlUnauth, authBody).Post("/login/mfa", d.studioMFAHandler.CompleteLogin)
		r.With(d.rlStatus).Get("/setup-status", d.authHandler.GetSetupStatus)
		r.Route("/oauth", func(r chi.Router) { d.oauthHandler.Routes(r, d.rlProviderSignIn) })
		r.With(d.rlAuthed).Post("/logout", d.authHandler.Logout)
		r.With(auth.RequireAuth, d.rlAuthed).Get("/me", d.authHandler.WhoAmI)
		mountSSHKeyRoutes(r, d)
		mountAccountDeleteRoutes(r, d)
		mountStudioAccountRoutes(r, d)
		r.With(auth.RequireAuth, auth.RequireSessionCredential, d.rlAuthed).Route("/mfa", func(r chi.Router) {
			r.Get("/", d.studioMFAHandler.Status)
			r.Post("/enroll", d.studioMFAHandler.Enroll)
			r.Post("/enroll/confirm", d.studioMFAHandler.ConfirmEnrollment)
			r.Post("/disable", d.studioMFAHandler.Disable)
			r.Post("/recovery-codes", d.studioMFAHandler.RegenerateRecoveryCodes)
		})
		if sessions != nil {
			r.With(auth.RequireAuth, auth.RequireSessionCredential, d.rlAuthed).Route("/sessions", sessions.Routes)
		}
		r.With(auth.RequireAuth, d.rlAuthed, auth.RequireUnrestrictedCredentialForWrites).Route("/users", func(r chi.Router) {
			r.With(auth.RequirePermission(auth.PermManageUsers)).Get("/", d.authHandler.ListUsers)
			r.With(auth.RequirePermission(auth.PermManageUsers)).Post("/", d.authHandler.CreateUser)
			r.With(auth.RequirePermission(auth.PermManageUsers)).Delete("/{userId}", d.authHandler.DeleteUser)
			r.With(auth.RequirePermission(auth.PermManageUsers)).Post("/{userId}/verify-email", d.authHandler.MarkEmailVerified)
			r.With(auth.RequirePermission(auth.PermManageUsers), auth.RequireSessionCredential).Post("/{userId}/mfa/reset", d.studioMFAHandler.AdminReset)
		})
		r.With(auth.RequireAuth, d.rlAuthed).Route("/tokens", func(r chi.Router) {
			r.Get("/", d.authHandler.ListTokens)
			r.With(d.rlTokenCreate).Post("/", d.authHandler.CreateToken)
			r.Delete("/{tokenHash}", d.authHandler.RevokeToken)
			r.Post("/{tokenHash}/expire", d.authHandler.ShortenToken)
			r.With(d.rlTokenCreate).Post("/{tokenHash}/rotate", d.authHandler.RotateToken)
		})
	})
}

// mountOrgAndAdminRoutes mounts /api/orgs and /api/admin.
func mountOrgAndAdminRoutes(r *chi.Mux, cfg config.AppConfig, d *handlerDeps) {
	creditsGate := mountCredits(d)
	mountPlanBudget(cfg, d)
	mountRetainedBackups(d)
	mountHeldBackupDownload(r, d)
	mountIAM(d)
	if d.creditsHandler != nil {
		r.Route("/api/credits", func(r chi.Router) {
			r.Use(auth.RequireAuth)
			r.Use(custommw.LimitBody(custommw.DefaultBodyLimit))
			d.creditsHandler.PersonRoutes(r, creditsGate)
		})
	}
	r.Route("/api/orgs", func(r chi.Router) {
		r.Use(auth.RequireAuth)
		// Membership and org lifecycle widen who holds authority, so a
		// narrowed PAT (project-bound or scope-limited) may only read here.
		r.Use(auth.RequireUnrestrictedCredentialForWrites)
		r.Use(custommw.LimitBody(custommw.DefaultBodyLimit))
		mountOwnershipTransfer(r, d)
		d.orgHandler.Routes(r, cfg.IsCloud(), d.rlOrgCreate)
	})
	mountNotices(r, d)
	r.Route("/api/admin", func(r chi.Router) {
		r.Use(auth.RequireAuth)
		// Service accounts keep their own gates: the bootstrap Job's capability
		// token may create the principals it manages, which the blanket
		// unrestricted-write gate below would refuse before the handler runs.
		r.Route("/service-accounts", func(r chi.Router) { d.svcAcctHandler.Routes(r) })
		// Before the unrestricted-write gate below: that gate answers a narrowed token with a 403, and
		// these routes must not answer anyone but a platform admin's session differently from a missing one.
		mountAdminAudit(r, d)
		r.Route("/analytics", func(r chi.Router) { d.adminAnalyticsHandler.Routes(r) })
		r.Route("/network", func(r chi.Router) { d.adminNetworkHandler.Routes(r) })
		if d.adminQueueHandler != nil {
			r.Route("/queue", func(r chi.Router) { d.adminQueueHandler.Routes(r) })
		}
		if d.dbIsolationHandler != nil {
			r.Route("/db-isolation", func(r chi.Router) { d.dbIsolationHandler.Routes(r) })
		}
		mountAbuseTriage(r, d)
		r.Group(func(r chi.Router) {
			r.Use(auth.RequireUnrestrictedCredentialForWrites)
			r.Group(func(r chi.Router) { d.adminHandler.Routes(r) })
			r.Group(func(r chi.Router) { d.adminConsoleHandler.Routes(r) })
			r.Route("/attention", func(r chi.Router) { mountAttention(r, d) })
			if d.adminSigningKeys != nil {
				r.Route("/signing-key", func(r chi.Router) { d.adminSigningKeys.Routes(r) })
			}
			if d.adminBehaviourHandler != nil {
				r.Route("/behaviour", func(r chi.Router) { d.adminBehaviourHandler.Routes(r) })
			}
			if d.tenantsAdminHandler != nil {
				r.Route("/tenant-containers", func(r chi.Router) { d.tenantsAdminHandler.Routes(r) })
			}
			r.Group(func(r chi.Router) { d.orgHandler.ConsoleRoutes(r) })
			r.Route("/tiers", func(r chi.Router) {
				r.Use(auth.RequirePermission(auth.PermViewAny))
				d.tierHandler.Routes(r)
			})
			r.With(auth.RequirePermission(auth.PermViewAny)).Get("/storage", d.storageBudgetH.Report)
			mountHostMonitoring(r, d)
			// Studio sign-in providers: the OAuth client decides who can sign in,
			// so only an unnarrowed platform-admin credential may change it.
			r.Route("/sso-providers", func(r chi.Router) {
				r.Use(auth.RequirePermission(auth.PermManageUsers))
				d.ssoHandler.Routes(r)
			})
		})
	})
}

// mountAbuseTriage mounts the triage agent's four routes. They take a service token that holds the
// triage capabilities and refuse every session and every other token, so they sit before the
// unrestricted-write gate, which would answer the agent's POSTs with a 403 of its own.
func mountAbuseTriage(r chi.Router, d *handlerDeps) {
	if d.abuseTriageHandler == nil {
		return
	}
	r.Route("/triage", func(r chi.Router) {
		d.abuseTriageHandler.Routes(r, custommw.RequireCapability(custommw.TriageReadCapability()), custommw.RequireCapability(custommw.TriageWriteCapability()))
	})
}

// mountAuthProviders serves a project's end-user sign-in providers (EXC-662):
// any Developer reads them; a write carries the client secret, so it is an
// Admin's (ADR 0022).
func mountAuthProviders(r *chi.Mux, sqlStore storage.OrgStore, store storage.InstanceStore, d *handlerDeps) {
	r.Route("/api/projects/{projectId}/auth-providers", func(r chi.Router) {

		r.Use(custommw.TenantContext)
		r.Use(auth.RequireAuth)
		r.Use(projectAccess(store, sqlStore, d)...)
		r.Use(custommw.RequireProjectRole(domain.OrgRoleDeveloper, store, sqlStore))
		r.Use(custommw.RequireProjectRoleForWrites(domain.OrgRoleAdmin, store, sqlStore))
		r.Use(d.activity)
		r.Get("/", d.provHandler.GetAuthProviders)
		r.Put("/{provider}", d.provHandler.PutAuthProvider)
		r.Delete("/{provider}", d.provHandler.DeleteAuthProvider)
	})
}

// mountAuthHooks serves the end-user auth hooks settings (EXC-662): Developer
// reads (host only; an Admin gets each full URL, so no read-only token), Admin
// writes; the flag goes first so that while it is off these answer as never mounted.
func mountAuthHooks(r *chi.Mux, sqlStore storage.OrgStore, store storage.InstanceStore, d *handlerDeps) {
	r.Route("/api/projects/{projectId}/auth-hooks", func(r chi.Router) {

		r.Use(custommw.TenantContext)
		r.Use(auth.RequireAuth)
		r.Use(projectAccess(store, sqlStore, d)...)
		r.Use(custommw.RequireProjectRole(domain.OrgRoleDeveloper, store, sqlStore))
		r.Use(custommw.RequireProjectRoleForWrites(domain.OrgRoleAdmin, store, sqlStore))
		r.Use(d.activity)
		r.With(auth.RequireWriteCapableForSecrets).Get("/", d.provHandler.GetAuthHooks)
		r.Post("/secret", d.provHandler.RotateAuthHookSecret)
		r.Delete("/secret", d.provHandler.DeleteAuthHookSecret)
		r.Put("/{hook}", d.provHandler.PutAuthHook)
	})
}
