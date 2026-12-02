package main

import (
	"context"
	"log"
	"time"

	"github.com/excalibase/provisioning-poc/internal/abuse"
	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/behaviour"
	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

const (
	codeLoadReconcileLockID   int64 = 0x6168_0acb_c0de_10ad
	codeLoadReconcileInterval       = time.Minute
)

// codeLoadReconcileWanted: no flag. The guard refuses at deploy time; this stops what already runs (EXC-844).
func codeLoadReconcileWanted(cfg config.AppConfig) bool { return cfg.AppHostingEnabled }

type codeLoadReconcileDeps struct {
	sqlStore storage.PlatformStore
	deploys  *service.AppDeployService
	alerts   *service.AlertingService
}

// startCodeLoadReconcile stops running apps whose stored environment loads outside code,
// once at boot and then every minute while this replica leads.
func startCodeLoadReconcile(cfg config.AppConfig, sqlStore storage.PlatformStore, deps *handlerDeps) func() {
	return newCodeLoadReconcileStarter(cfg, codeLoadReconcileDeps{sqlStore: sqlStore, deploys: deps.appDeploySvc, alerts: deps.alerts})
}

func newCodeLoadReconcileStarter(cfg config.AppConfig, deps codeLoadReconcileDeps) func() {
	idle := func() {
		// app hosting off, or the parts are missing
	}
	if !codeLoadReconcileWanted(cfg) || deps.sqlStore == nil || deps.deploys == nil {
		return idle
	}
	var sink abuse.CodeLoadSink
	if tables, ok := deps.sqlStore.(codeLoadTables); ok {
		sink = newCodeLoadReviews(tables, tables, behaviour.Rules{MuteDays: cfg.Behaviour.MuteDays, GrowthFactor: cfg.Behaviour.GrowthFactor})
	}
	reconciler := service.NewCodeLoadReconciler(apphost.NewPostgresAppStore(deps.sqlStore.DB()), deps.deploys, sink, deps.sqlStore)
	if deps.alerts != nil {
		reconciler.WithAlerts(deps.alerts)
	}
	log.Printf("code-load reconcile started: running apps that load outside code are stopped, every %s", codeLoadReconcileInterval)
	return reconciler.Start(context.Background(), service.NewLeadership(standingLock(deps.sqlStore, codeLoadReconcileLockID)), codeLoadReconcileInterval)
}
