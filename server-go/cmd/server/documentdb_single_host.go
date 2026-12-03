package main

import (
	"context"
	"log"
	"time"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/docbrowser"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// singleHostGateways reads a single host's DocumentDB gateway CA for the
// document browser (EXC-576), from the gateway container itself.
type singleHostGateways struct{ docker provisioner.DockerClient }

func (g singleHostGateways) GatewayCA(ctx context.Context, projectID string) ([]byte, error) {
	state, err := g.docker.ContainerState(ctx, provisioner.DocumentDBGatewayName(projectID))
	if err != nil {
		return nil, err
	}
	if !state.Running {
		return nil, docbrowser.ErrGatewayNotReady
	}
	return provisioner.DocumentDBGatewayCA(ctx, g.docker, projectID)
}

const (
	documentDBGatewayWatchLockID   int64 = 0x6464_6267_7477_0576
	documentDBGatewayWatchInterval       = 30 * time.Second
)

// startDocumentDBGatewayWatch restarts single-host gateways whose database
// restarted under them (EXC-576); Kubernetes restarts its own pods.
func startDocumentDBGatewayWatch(cfg config.AppConfig, sqlStore storage.PlatformStore, provSvc *service.ProvisioningService) func() {
	if !documentDBGatewayWatchWanted(cfg) {
		return func() {
			// no single-host DocumentDB gateways to watch
		}
	}
	lock := leaderLock(sqlStore, documentDBGatewayWatchLockID)
	log.Printf("DocumentDB gateway watch started (every %s)", documentDBGatewayWatchInterval)
	return provSvc.StartDocumentDBGatewayWatch(context.Background(), service.NewLeadership(lock), documentDBGatewayWatchInterval)
}

const (
	documentRecordSyncLockID   int64 = 0x6464_6272_6563_0930
	documentRecordSyncInterval       = 5 * time.Minute
)

// startDocumentRecordSync gives every DocumentDB project that has declared
// collections the engine's record, and keeps it true to its gateway (EXC-930).
// The same pass runs on Kubernetes and on a single host.
func startDocumentRecordSync(cfg config.AppConfig, sqlStore storage.PlatformStore, provSvc *service.ProvisioningService) func() {
	if !documentRecordSyncWanted(cfg) {
		return func() {
			// the engine is not asked to serve DocumentDB projects
		}
	}
	lock := leaderLock(sqlStore, documentRecordSyncLockID)
	log.Printf("DocumentDB engine record sync started (every %s)", documentRecordSyncInterval)
	return provSvc.StartDocumentRecordSync(context.Background(), service.NewLeadership(lock), documentRecordSyncInterval)
}

func documentRecordSyncWanted(cfg config.AppConfig) bool {
	return cfg.DocumentDBEnabled && cfg.Features().Enabled(context.Background(), features.DocumentDBEngine)
}

func documentDBGatewayWatchWanted(cfg config.AppConfig) bool {
	return cfg.ProvisionerMode == "docker" && cfg.DocumentDBEnabled
}

// buildSingleHostEndpoints describes a single host's projects as reached on
// its loopback (EXC-576), or is nil off a single host.
func buildSingleHostEndpoints(cfg config.AppConfig, store storage.InstanceStore, docker provisioner.DockerClient) *service.SingleHostEndpointService {
	if cfg.ProvisionerMode != "docker" || docker == nil {
		return nil
	}
	endpoints := service.NewSingleHostEndpointService(store, docker)
	endpoints.PublishesOnEveryInterface(cfg.DockerDBPublic)
	return endpoints
}
