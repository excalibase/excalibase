package main

import (
	"context"
	"net/http"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/handler"
	"github.com/go-chi/chi/v5"
)

// mountDeployRollbackRoutes mounts what takes an app back to an earlier version: redeploying a deploy, and
// (EXC-918) switching traffic back to the standby copies that blue-green keeps warm. The switch back is
// not mounted, so it answers 404, while blue-green is off.
func mountDeployRollbackRoutes(r chi.Router, sqlStore any, d *handlerDeps, dev func(http.Handler) http.Handler) {
	r.With(dev).Post("/deploys/{deployId}/redeploy", d.appDeployHandler.Redeploy)
	switchBack := handler.NewAppSwitchBackHandler(d.appDeploySvc)
	if audit, ok := sqlStore.(interface {
		LogAudit(ctx context.Context, entry *domain.AuditEntry) error
	}); ok {
		switchBack.SetAuditLog(audit)
	}
	r.With(features.Require(d.features, features.AppBlueGreen), dev).Post("/switch-back", switchBack.SwitchBack)
	mountCanaryRoutes(r, sqlStore, d, dev)
}

// mountCanaryRoutes mounts the end of a canary deploy (EXC-919). The promote is not mounted, so it answers 404,
// while canary deploys are off; the abort always is, so a canary left running when they went off can be stopped.
func mountCanaryRoutes(r chi.Router, sqlStore any, d *handlerDeps, dev func(http.Handler) http.Handler) {
	canary := handler.NewAppCanaryHandler(d.appDeploySvc)
	canary.SetDeployWait(d.appDeployHandler.DeployWait())
	if audit, ok := sqlStore.(interface {
		LogAudit(ctx context.Context, entry *domain.AuditEntry) error
	}); ok {
		canary.SetAuditLog(audit)
	}
	r.With(features.Require(d.features, features.AppCanary), dev).Post("/deploys/{deployId}/promote", canary.Promote)
	r.With(dev).Post("/deploys/{deployId}/abort", canary.Abort)
}
