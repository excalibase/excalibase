package main

import (
	"context"
	"log"
	"os"
	"time"

	"github.com/excalibase/provisioning-poc/internal/abuse"
	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/behaviour"
	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/handler"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/vaultclient"
)

// startAppRolloutSweeper ends deploys whose rollout watch died with the
// replica running it; a no-op when app hosting is off.
func startAppRolloutSweeper(cfg config.AppConfig, sqlStore storage.PlatformStore, deploys *service.AppDeployService) func() {
	if !cfg.AppHostingEnabled || deploys == nil {
		return func() {
			// app hosting is off: no deploys to resume
		}
	}
	lock := leaderLock(sqlStore, appRolloutSweepLockID)
	return deploys.StartRolloutSweeper(context.Background(), service.NewLeadership(lock), appRolloutSweepInterval)
}

const (
	appRolloutSweepLockID   int64 = 0x6168_0acb_3a9d_52e1
	appRolloutSweepInterval       = time.Minute
)

// The image watcher asks each opted-in app's registry at most every five
// minutes plus jitter; its loop wakes every 30s to start the checks that are due.
const (
	appImageWatchLockID   int64 = 0x6168_0acb_1a6e_57c4
	appImageWatchInterval       = 5 * time.Minute
	appImageWatchTick           = 30 * time.Second
)

// imageWatcherWanted: auto-deploy is part of the pipeline, dark until it is on (EXC-554).
func imageWatcherWanted(ctx context.Context, cfg config.AppConfig, flags features.Flags) bool {
	return cfg.AppHostingEnabled && features.Enabled(ctx, flags, features.Pipeline)
}

// startImageWatcher runs auto-deploy (EXC-542) on the leading replica.
func startImageWatcher(cfg config.AppConfig, flags features.Flags, sqlStore storage.PlatformStore, deploys *service.AppDeployService) func() {
	if !imageWatcherWanted(context.Background(), cfg, flags) || sqlStore == nil || deploys == nil {
		return func() {
			// no app hosting, pipeline dark or no platform store: nothing to watch
		}
	}
	lock := leaderLock(sqlStore, appImageWatchLockID)
	watcher := service.NewImageWatcher(apphost.NewPostgresAppStore(sqlStore.DB()), deploys, appImageWatchInterval)
	return watcher.Start(context.Background(), service.NewLeadership(lock), appImageWatchTick)
}

// newProxyGuard refuses proxy and VPN nodes on every app path and records each refusal (EXC-755).
func newProxyGuard(cfg config.AppConfig, audit abuse.AuditWriter) *abuse.AppGuard {
	guard := abuse.NewAppGuard(cfg.Features(), audit)
	if tables, ok := audit.(codeLoadTables); ok {
		guard.WithCodeLoadSink(newCodeLoadReviews(tables, tables, behaviour.Rules{MuteDays: cfg.Behaviour.MuteDays, GrowthFactor: cfg.Behaviour.GrowthFactor}))
	} else {
		log.Printf("app guard: the platform store keeps no review tables; refused environments are audited but not reviewed")
	}
	return guard
}

func newAppSecretHandler(cfg config.AppConfig, sqlStore storage.PlatformStore, vc vaultclient.VaultClient) *handler.AppSecretHandler {
	h := handler.NewAppSecretHandler(apphost.NewPostgresAppStore(sqlStore.DB()), vc)
	h.SetProxyGuard(newProxyGuard(cfg, sqlStore))
	return h
}

func newAppDeployHandler(deploys handler.AppDeployer, flags features.Flags, deployWait time.Duration) *handler.AppDeployHandler {
	h := handler.NewAppDeployHandler(deploys)
	h.SetFeatures(flags)
	h.SetDeployWait(deployWait)
	return h
}

// releaseDeployClaims is what a stopping replica does with the deploys it watches.
func releaseDeployClaims(deploys *service.AppDeployService) func() {
	if deploys == nil {
		return func() { /* no app hosting here: no claims to give up */ }
	}
	return deploys.ReleaseClaims
}

// appsWaitForHostFirewall says whether apps are held until the host firewall is healthy;
// HOST_FIREWALL=off turns that off.
func appsWaitForHostFirewall(cfg config.AppConfig) bool {
	return cfg.HostFirewallContainer != "" && os.Getenv("HOST_FIREWALL") != "off"
}
