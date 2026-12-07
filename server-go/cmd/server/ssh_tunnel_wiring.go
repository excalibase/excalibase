package main

import (
	"context"
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/handler"
	custommw "github.com/excalibase/provisioning-poc/internal/middleware"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// mountDatabaseDoors mounts the ways into a database beside its main public
// port: the replicas' read-only address and the SSH tunnel switch.
func mountDatabaseDoors(r *chi.Mux, sqlStore storage.OrgStore, store storage.InstanceStore, d *handlerDeps) {
	mountDBReadAddress(r, sqlStore, store, d)
	mountSSHTunnelSwitch(r, sqlStore, store, d)
}

// mountSSHTunnelSwitch serves a project's SSH tunnel switch (EXC-966): reads
// Developer+, changing it Admin+ from a signed-in session only; unmounted
// while sshbastion is off.
func mountSSHTunnelSwitch(r *chi.Mux, sqlStore storage.OrgStore, store storage.InstanceStore, d *handlerDeps) {
	tunnelSwitch := newSSHTunnelSwitchHandler(sqlStore)
	r.Route("/api/projects/{projectId}/ssh-tunnel", func(r chi.Router) {
		r.Use(features.Require(d.features, features.SSHBastion))
		r.Use(custommw.TenantContext)
		r.Use(auth.RequireAuth)
		r.Use(sessionOnlyWrites)
		r.Use(projectAccess(store, sqlStore, d)...)
		r.Use(custommw.RequireProjectRole(domain.OrgRoleDeveloper, store, sqlStore))
		r.Use(custommw.RequireProjectRoleForWrites(domain.OrgRoleAdmin, store, sqlStore))
		r.Use(custommw.RequireProjectDatabase(store))
		r.Use(d.activity)
		tunnelSwitch.Routes(r)
	})
}

// newSSHTunnelSwitchHandler builds the handler over the platform store. A
// store that cannot keep switches leaves it unwired, which answers 503.
func newSSHTunnelSwitchHandler(sqlStore any) *handler.SSHTunnelSwitchHandler {
	audit, _ := sqlStore.(interface {
		LogAudit(ctx context.Context, entry *domain.AuditEntry) error
	})
	switches, ok := sqlStore.(storage.SSHTunnelSwitchStore)
	if !ok {
		return handler.NewSSHTunnelSwitchHandler(nil, audit)
	}
	return handler.NewSSHTunnelSwitchHandler(switches, audit)
}

// sessionOnlyWrites lets reads through and refuses a change made with anything
// but a signed-in session, before the project is looked up. A token bound to
// another project goes on to project access instead, which answers it 404 as
// on every project route; the handler asks for a session again in any case.
func sessionOnlyWrites(next http.Handler) http.Handler {
	sessionOnly := auth.RequireSessionCredential(next)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		read := r.Method == http.MethodGet || r.Method == http.MethodHead
		if read || !auth.TokenBoundToProject(auth.GetToken(r.Context()), chi.URLParam(r, "projectId")) {
			next.ServeHTTP(w, r)
			return
		}
		sessionOnly.ServeHTTP(w, r)
	})
}
