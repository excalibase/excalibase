package main

import (
	"context"
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/handler"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	custommw "github.com/excalibase/provisioning-poc/internal/middleware"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/vaultclient"
)

// flaggedContainers is a container store that knows no container while the
// project containers feature is off, so a prj- id stays an unknown project.
type flaggedContainers struct {
	flags features.Flags
	inner storage.ContainerFinder
}

func (f flaggedContainers) FindProject(ctx context.Context, id string) (*domain.Project, error) {
	if f.inner == nil || !features.Enabled(ctx, f.flags, features.ProjectContainers) {
		return nil, storage.ErrContainerNotFound
	}
	return f.inner.FindProject(ctx, id)
}

// containerAccessOptions gives the project gate the container store, behind the feature.
func containerAccessOptions(d *handlerDeps) []custommw.AccessOption {
	if d.containerFinder == nil {
		return nil
	}
	return []custommw.AccessOption{custommw.WithContainers(flaggedContainers{flags: d.features, inner: d.containerFinder})}
}

// mountContainerProjects attaches the project container API (EXC-764 P4),
// behind FEATURE_PROJECTCONTAINERS: list and create projects, list a project's
// services, delete an empty project.
func mountContainerProjects(r *chi.Mux, sqlStore storage.OrgStore, store storage.InstanceStore, d *handlerDeps) {
	if d.containerProjects == nil {
		return
	}
	h := d.containerProjects
	h.SetOrgGuard(d.orgGuard)
	if d.provHandler != nil {
		h.SetDatabaseAdder(d.provHandler)
	}
	on := features.Require(d.features, features.ProjectContainers)
	r.With(on, auth.RequireAuth).Get("/api/projects", h.List)
	// A project-bound token may not mint projects, as with /api/provision.
	r.With(on, auth.RequireAuth, auth.RequireUnboundCredential, custommw.LimitBody(custommw.DefaultBodyLimit)).Post("/api/projects", h.Create)

	gate := append([]func(http.Handler) http.Handler{on, custommw.TenantContext, auth.RequireAuth}, projectAccess(store, sqlStore, d)...)
	r.With(append(gate, custommw.RequireProjectRole(domain.OrgRoleViewer, store, sqlStore))...).Get("/api/projects/{projectId}/services", h.Services)
	r.With(append(gate, custommw.RequireProjectRole(domain.OrgRoleAdmin, store, sqlStore))...).Delete("/api/projects/{projectId}", h.Delete)
	// A database spends the org's budget: never a project-bound token, as with creating a project.
	add := append(gate, auth.RequireUnboundCredential, custommw.LimitBody(custommw.DefaultBodyLimit), custommw.RequireProjectRole(domain.OrgRoleAdmin, store, sqlStore))
	r.With(add...).Post("/api/projects/{projectId}/databases", h.AddDatabase)
}

// buildContainerProjects is the API's handler over a store that holds containers,
// or nil for one that does not (the file store).
func buildContainerProjects(sqlStore storage.PlatformStore, provSvc *service.ProvisioningService) *handler.ContainerProjectHandler {
	projects, ok := any(sqlStore).(storage.ProjectWriteStore)
	if !ok || provSvc == nil {
		return nil
	}
	limit := func(ctx context.Context, orgID string) (int, error) {
		limit, _, err := provSvc.OrgProjectLimit(ctx, orgID)
		return limit, err
	}
	return handler.NewContainerProjectHandler(projects, sqlStore, limit)
}

// newProvisioningService builds provisioning over the platform store and gives it the store's project
// containers, which it adds databases to (EXC-946). The file store holds none.
func newProvisioningService(store storage.InstanceStore, factory *provisioner.Factory, k8sClient k8s.KubeClient) *service.ProvisioningService {
	provSvc := service.NewProvisioningService(store, factory, k8sClient)
	if containers, ok := store.(storage.ProjectWriteStore); ok {
		provSvc.SetContainerStore(containers)
	}
	return provSvc
}

// appDatabasesFor answers which databases an app may be given: its project's own, and with
// FEATURE_MULTI_DATABASE on every other database of its container. The file store holds no containers.
func appDatabasesFor(cfg config.AppConfig, store storage.InstanceStore) *service.AppDatabases {
	containers, _ := store.(service.ContainerDatabaseReader)
	return service.NewAppDatabases(store, containers, cfg.Features())
}

// newAppEnvResolver resolves app variables, and a reference may name any database appDatabasesFor gives.
func newAppEnvResolver(cfg config.AppConfig, vc vaultclient.VaultClient, store storage.InstanceStore) (*service.AppEnvResolver, *service.AppDatabases) {
	resolver := service.NewAppEnvResolver(vc, store)
	resolver.SetFeatures(cfg.Features())
	databases := appDatabasesFor(cfg, store)
	resolver.SetAppDatabases(databases)
	return resolver, databases
}
