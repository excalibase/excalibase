package main

import (
	"context"
	"os"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/handler"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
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
