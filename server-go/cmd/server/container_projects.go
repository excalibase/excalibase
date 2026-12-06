package main

import (
	"context"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/handler"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	custommw "github.com/excalibase/provisioning-poc/internal/middleware"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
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

// containerAddRecoveryEvery is how often interrupted adds into project containers are looked for again.
const containerAddRecoveryEvery = 5 * time.Minute

// recoverInterruptedAdds settles the database adds a dead process left half built, so the project is
// usable and the add can be made again (EXC-426, EXC-943). Each takes the build's lease, so a live add
// is left. Adds into project containers are looked for again until the server is told to stop, because
// a deploy can stop the pod that held a build after the new one looked.
func recoverInterruptedAdds(provSvc *service.ProvisioningService) {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()
	if ids := provSvc.RecoverInterruptedDatabaseAdds(context.WithoutCancel(ctx)); len(ids) > 0 {
		log.Printf("recovered interrupted database adds: %v", ids)
	}
	provSvc.RunContainerAddRecovery(ctx, containerAddRecoveryEvery)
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
