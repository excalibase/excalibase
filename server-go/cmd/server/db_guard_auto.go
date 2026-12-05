package main

import (
	"context"
	"log"
	"time"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/dbguard"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/features"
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

// startAutoBan runs the detector on the leading replica and returns its stop.
func startAutoBan(cfg config.AppConfig, sqlStore storage.PlatformStore, endpoints *service.DBEndpointService) func() {
	if endpoints == nil || !autoBanWanted(cfg, sqlStore) {
		return func() {
			// not wanted here: nothing to stop
		}
	}
	settings, err := cfg.DBGuardAuto.Settings()
	if err != nil {
		log.Fatalf("automatic ban: %v", err)
	}
	view := newAttackView(cfg, pgstore.NewAdminConsole(sqlStore.DB()))
	audit, _ := sqlStore.(dbguard.Auditor)
	detector := dbguard.New(dbguard.Deps{
		Reporter: view, Banner: endpoints, Audit: audit, Flags: cfg.Features(),
		Settings: settings, Edge: view.EdgeAddresses, Now: time.Now,
	})
	if settings.DryRun {
		log.Print("automatic ban: dry run, bans are logged and audited, none is placed")
	}
	return dbguard.Start(context.Background(), detector, service.NewLeadership(leaderLock(sqlStore, autoBanLockID)), settings.Interval)
}
