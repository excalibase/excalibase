package main

import (
	"context"
	"log"
	"os"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/handler"
	"github.com/excalibase/provisioning-poc/internal/importrun"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
	pgstore "github.com/excalibase/provisioning-poc/internal/storage/postgres"
	"github.com/excalibase/provisioning-poc/internal/tableimport"
)

// newTableImportHandler loads imports through the schema browser's pools,
// under the platform statement and lock timeouts, sized by the org's plan.
func newTableImportHandler(cfg config.AppConfig, schemaHandler *handler.SchemaHandler,
	store storage.InstanceStore, sqlStore storage.PlatformStore) *handler.TableImportHandler {
	// A process killed mid-import leaves its spool file behind.
	handler.SweepImportSpool(os.TempDir())
	loader := tableimport.Loader{
		StatementTimeout: cfg.ProjectDBStatementTimeout,
		LockTimeout:      cfg.ProjectDBLockTimeout,
	}
	imports := handler.NewTableImportHandler(schemaHandler.NewImportTarget(loader),
		importLimits(cfg, service.NewOrgPlanTiers(store, sqlStore)), tableimport.NewSheetsFetcher(), sqlStore)
	imports.SetProjectLock(importLockOf(cfg.ProvisioningReplicas, sqlStore))
	imports.SetRuns(importRunStore(sqlStore), schemaHandler.NewImportProbe())
	imports.SetAnnouncer(schemaHandler.AnnounceImported)
	return imports
}

// importLockOf is the one-import-per-project claim shared across replicas: none
// with one replica, whose in-process claim is the whole claim. A load may take
// minutes, so it waits beside the long operations, never in the inner pool.
func importLockOf(replicas int, store any) func(int64) storage.LeaderLock {
	if replicas < 2 {
		return nil
	}
	return lifecycleLockOf(store)
}

// importLimits follows the org's plan in cloud mode; a self-hosted platform
// enforces no plan, so it gets the largest allowance.
func importLimits(cfg config.AppConfig, plans service.PlanTiers) handler.ImportLimits {
	return func(ctx context.Context, projectID string) (tableimport.Limits, error) {
		if !cfg.IsCloud() {
			return tableimport.ForTier(domain.Enterprise)
		}
		tier, err := plans.ProjectPlanTier(ctx, projectID)
		if err != nil {
			return tableimport.Limits{}, err
		}
		return tableimport.ForTier(tier)
	}
}

// importRunStore records imports in the platform database, so every replica reads them. Without one (tests) they
// are kept in this process.
func importRunStore(sqlStore storage.PlatformStore) importrun.Store {
	if pg, ok := sqlStore.(*pgstore.Store); ok {
		return pgstore.NewImportRunTable(pg)
	}
	return importrun.NewMemoryStore()
}

// importReapLockID is the leader claim of the loop that settles imports whose server stopped (EXC-1179).
const importReapLockID int64 = 0x696d_706f_5265_6170

// startImportReaper settles the imports an earlier server left RUNNING, on the leading replica only.
func startImportReaper(sqlStore storage.PlatformStore, imports *handler.TableImportHandler) func() {
	if imports == nil {
		return func() { /* no import handler here: nothing runs in the background */ }
	}
	leader := service.NewLeadership(leaderLock(sqlStore, importReapLockID))
	stop := imports.Runs().StartReaper(context.Background(), leader, importrun.ReapInterval)
	return func() {
		stop()
		_ = leader.Close(context.Background())
	}
}

// waitForImportRuns holds a stopping server for the imports it runs, up to migrationShutdownWait. One that is
// still going is left to the reaper.
func waitForImportRuns(imports *handler.TableImportHandler) func() {
	if imports == nil {
		return func() { /* no import handler here: no runs to wait for */ }
	}
	return func() {
		ctx, cancel := context.WithTimeout(context.Background(), migrationShutdownWait)
		defer cancel()
		if !imports.Runs().Wait(ctx) {
			log.Printf("WARN: shutdown: table imports still running after %s are left to the reaper", migrationShutdownWait)
		}
	}
}
