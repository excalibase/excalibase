package main

import (
	"context"
	"errors"
	"log"
	"time"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/dbguard"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
	pgstore "github.com/excalibase/provisioning-poc/internal/storage/postgres"
)

// One replica at a time runs the automatic ban detector (EXC-923).
const autoBanLockID int64 = 0x6168_0acb_d6a2_0923

// autoBanWanted: only a Kubernetes install with both flags on, Loki to read and
// a store that holds bans. Off, nothing is read and nothing is banned.
func autoBanWanted(cfg config.AppConfig, sqlStore storage.PlatformStore) bool {
	if cfg.ProvisionerMode != string(domain.ModeK8s) || cfg.LokiURL == "" || sqlStore == nil {
		return false
	}
	flags := cfg.Features()
	if !features.Enabled(context.Background(), flags, features.DBGuard) || !features.Enabled(context.Background(), flags, features.DBGuardAuto) {
		return false
	}
	_, holdsBans := sqlStore.(storage.DBBanStore)
	return holdsBans
}

// The platform store is what the detector audits to and remembers from.
var (
	_ dbguard.Auditor = (*pgstore.Store)(nil)
	_ dbguard.History = (*pgstore.Store)(nil)
	_ dbguard.Nodes   = (*k8s.Client)(nil)
)

// errAutoBanNeeds is what the boot says when the detector's collaborators are missing.
var errAutoBanNeeds = errors.New("automatic ban: the platform store must audit and keep the ban history, and the Kubernetes client must list nodes")

// autoBanCollaborators are what the detector acts through; one of them missing
// refuses the boot, so no ban is ever placed without its audit row.
func autoBanCollaborators(sqlStore storage.PlatformStore, kube k8s.KubeClient) (dbguard.Auditor, dbguard.History, dbguard.Nodes, error) {
	audit, audits := sqlStore.(dbguard.Auditor)
	history, remembers := sqlStore.(dbguard.History)
	nodes, lists := kube.(dbguard.Nodes)
	if !audits || !remembers || !lists {
		return nil, nil, nil, errAutoBanNeeds
	}
	return audit, history, nodes, nil
}

// startAutoBan runs the detector on the leading replica and returns its stop.
func startAutoBan(cfg config.AppConfig, sqlStore storage.PlatformStore, endpoints *service.DBEndpointService, kube k8s.KubeClient) func() {
	if endpoints == nil || !autoBanWanted(cfg, sqlStore) {
		return func() {
			// not wanted here: nothing to stop
		}
	}
	settings, err := cfg.DBGuardAuto.Settings()
	if err != nil {
		log.Fatalf("automatic ban: %v", err)
	}
	audit, history, nodes, err := autoBanCollaborators(sqlStore, kube)
	if err != nil {
		log.Fatal(err)
	}
	view := newAttackView(cfg, pgstore.NewAdminConsole(sqlStore.DB()))
	detector := dbguard.New(dbguard.Deps{
		Reporter: view, Banner: endpoints, Audit: audit, History: history, Nodes: nodes, Flags: cfg.Features(),
		Settings: settings, Edge: view.EdgeAddresses, Now: time.Now,
	})
	if settings.DryRun {
		log.Print("automatic ban: dry run, bans are logged and audited, none is placed")
	}
	if !settings.ConnEnforce {
		log.Print("automatic ban: connection floods are audited as would-be bans only (DB_GUARD_AUTO_CONN_ENFORCE is off)")
	}
	return dbguard.Start(context.Background(), detector, service.NewLeadership(leaderLock(sqlStore, autoBanLockID)), settings.Interval)
}
