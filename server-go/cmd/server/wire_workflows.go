package main

import (
	"context"
	"log"
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/edgefn"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/handler"
	custommw "github.com/excalibase/provisioning-poc/internal/middleware"
	"github.com/excalibase/provisioning-poc/internal/orgguard"
	"github.com/excalibase/provisioning-poc/internal/storage"
	pgstore "github.com/excalibase/provisioning-poc/internal/storage/postgres"
	"github.com/excalibase/provisioning-poc/internal/vaultclient"
	"github.com/excalibase/provisioning-poc/internal/workflow/engine"
	"github.com/excalibase/provisioning-poc/internal/workflow/tmpl"
)

const (
	// A definition is at most 256 KiB before JSON escaping.
	workflowSourceBodyLimit = 2 << 20
	workflowRunBodyLimit    = 1 << 20
)

// workflowParts are the workflow routes and the engine behind them. The engine
// is nil where workflows cannot run.
type workflowParts struct {
	handler *handler.WorkflowHandler
	engine  *engine.Engine
}

// newWorkflows builds the routes and, with the flag on over the Postgres
// platform store, the engine. Elsewhere the routes answer 503.
func newWorkflows(cfg config.AppConfig, sqlStore storage.PlatformStore, vc vaultclient.VaultClient, guard *orgguard.Guard) workflowParts {
	pg, ok := sqlStore.(*pgstore.Store)
	if !features.Enabled(context.Background(), cfg.Features(), features.Workflows) || !ok {
		return workflowParts{handler: handler.NewWorkflowHandler(nil, nil, nil)}
	}
	sandbox := tmpl.NewSandbox(tmpl.Options{})
	if err := sandbox.Ready(); err != nil {
		log.Printf("WARN: workflows: the expression evaluator is not usable, so tasks with templates are held: %v", err)
	}
	runner, err := engine.New(engine.Config{Store: pg, Schedules: pg, Secrets: edgefn.NewSecretsStore(vc), Gate: guard, Evaluator: sandbox})
	if err != nil {
		log.Printf("ERROR: workflows are not offered: %v", err)
		return workflowParts{handler: handler.NewWorkflowHandler(nil, nil, nil)}
	}
	return workflowParts{handler: handler.NewWorkflowHandler(pg, runner, pg), engine: runner}
}

// startWorkflowEngine runs the engine on every replica; the returned stop waits
// for the tasks in flight.
func startWorkflowEngine(parts workflowParts) func() {
	if parts.engine == nil {
		return func() {
			// workflows are off: nothing runs
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		if err := parts.engine.Run(ctx); err != nil {
			log.Printf("ERROR: workflow engine: %v", err)
		}
	}()
	log.Printf("workflows: the engine is running")
	return func() {
		cancel()
		<-done
	}
}

// mountWorkflowRoutes mounts /api/projects/{projectId}/workflows and
// /workflow-executions: unmounted, so 404, while the flag is off.
func mountWorkflowRoutes(r *chi.Mux, sqlStore storage.OrgStore, store storage.InstanceStore, d *handlerDeps) {
	h := d.workflows.handler
	if h == nil {
		return
	}
	gates := []func(http.Handler) http.Handler{features.Require(d.features, features.Workflows), custommw.TenantContext, auth.RequireAuth}
	gates = append(append(gates, projectAccess(store, sqlStore, d)...), d.activity)
	dev := custommw.RequireProjectRole(domain.OrgRoleDeveloper, store, sqlStore)
	r.Route("/api/projects/{projectId}/workflows", func(r chi.Router) {
		r.Use(gates...)
		source := custommw.LimitBody(workflowSourceBodyLimit)
		r.Get("/", h.List)
		r.With(source).Post("/validate", h.Validate)
		r.With(dev, source).Post("/", h.Create)
		r.Get("/{workflowId}", h.Get)
		r.With(dev, source).Put("/{workflowId}", h.Update)
		r.With(dev).Delete("/{workflowId}", h.Delete)
		r.With(dev).Post("/{workflowId}/enable", h.Enable)
		r.With(dev).Post("/{workflowId}/disable", h.Disable)
		r.Get("/{workflowId}/revisions", h.ListRevisions)
		r.Get("/{workflowId}/revisions/{revision}", h.GetRevision)
		r.With(dev, custommw.LimitBody(workflowRunBodyLimit)).Post("/{workflowId}/executions", h.Start)
	})
	r.Route("/api/projects/{projectId}/workflow-executions", func(r chi.Router) {
		r.Use(gates...)
		r.Get("/", h.ListExecutions)
		r.Get("/{executionId}", h.GetExecution)
		r.With(dev, auth.RequireWriteCapableForSecrets).Get("/{executionId}/logs", h.Logs)
		r.With(dev).Post("/{executionId}/kill", h.Kill)
	})
}
