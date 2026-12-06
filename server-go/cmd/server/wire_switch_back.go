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
}
