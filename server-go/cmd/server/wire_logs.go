package main

import (
	"context"
	"errors"
	"net/http"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/handler"
	custommw "github.com/excalibase/provisioning-poc/internal/middleware"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/vaultclient"
	"github.com/go-chi/chi/v5"
)

// newLogDrainService serves log forwarding (EXC-658); nil without the
// platform DB tables, or on a single host without its stored logs. It runs no loop: the forwarder pod pulls.
func newLogDrainService(cfg config.AppConfig, sqlStore any, vc vaultclient.VaultClient, provSvc *service.ProvisioningService) *service.LogDrainService {
	drains, ok := sqlStore.(service.LogDrainStore)
	if !ok || !cfg.LogDrainsAvailable() {
		return nil
	}
	var logs service.ProjectLogReader
	lokiURL, singleHost := drainLogStore(cfg)
	if lokiURL != "" {
		logs = service.NewLokiReader(lokiURL, &http.Client{})
	}
	instances := func(projectID string) (*domain.DatabaseInstance, error) {
		inst, err := provSvc.GetInstance(projectID)
		if err != nil {
			if errors.Is(err, service.ErrProjectNotFound) {
				return nil, err
			}
			return nil, storage.ReadFailed(theProject, err)
		}
		return inst, nil
	}
	return service.NewLogDrainService(service.LogDrainDeps{Store: drains, Vault: vc, Instances: instances, Logs: logs, SingleHost: singleHost})
}

// drainLogStore is the Loki drains read: on a single host the one hostlogs
// fills (EXC-672), with its shipper's labels; otherwise the chart's.
func drainLogStore(cfg config.AppConfig) (string, bool) {
	if cfg.ProvisionerMode != singleHostMode {
		return cfg.LokiURL, false
	}
	if !cfg.HostLogsAvailable() {
		return "", false
	}
	return cfg.HostLogs.LokiURL, true
}

func newLogDrainsHandler(drains *service.LogDrainService, sqlStore any) *handler.LogDrainsHandler {
	if drains == nil {
		return nil
	}
	audit, _ := sqlStore.(interface {
		LogAudit(ctx context.Context, entry *domain.AuditEntry) error
	})
	return handler.NewLogDrainsHandler(drains, audit)
}

func newLogForwarderHandler(drains *service.LogDrainService, token string) *handler.LogForwarderHandler {
	if drains == nil {
		return nil
	}
	return handler.NewLogForwarderHandler(drains, token)
}

// mountLogDrains serves a project's log forwarding (EXC-658): only Admins
// see or change drains. The forwarder pod pulls batches with its own token.
func mountLogDrains(r *chi.Mux, sqlStore storage.OrgStore, store storage.InstanceStore, d *handlerDeps) {
	if d.logDrainsHandler != nil {
		r.Route("/api/projects/{projectId}/log-drains", func(r chi.Router) {
			r.Use(custommw.TenantContext)
			r.Use(auth.RequireAuth)
			r.Use(projectAccess(store, sqlStore, d)...)
			r.Use(custommw.RequireProjectRole(domain.OrgRoleAdmin, store, sqlStore))
			r.Use(d.rlAuthed)
			d.logDrainsHandler.Routes(r)
		})
	}
	if d.logForwarderHandler != nil {
		d.logForwarderHandler.Mount(r, custommw.RequireInternalListener)
	}
	// The serverless waker on every server (EXC-995), from inside the cluster only.
	if d.wakerHandler != nil {
		d.wakerHandler.Mount(r, custommw.RequireInternalListener)
	}
}
