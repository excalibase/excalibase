package main

import (
	"context"
	"fmt"
	"log"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
	pgstore "github.com/excalibase/provisioning-poc/internal/storage/postgres"
)

// Provisioning keeps no state on its own disk: what two replicas must agree on lives in the
// platform database, so a second replica needs no volume of the first.

// buildParameterGroupStore keeps parameter groups in the platform database. Its error must abort
// boot: a nil store would panic on the first request.
func buildParameterGroupStore(sqlStore storage.PlatformStore) (storage.ParameterGroupStore, error) {
	platform, ok := sqlStore.(*pgstore.Store)
	if !ok {
		return nil, fmt.Errorf("parameter groups need the Postgres platform store, got %T", sqlStore)
	}
	return pgstore.NewParameterGroups(platform), nil
}

// buildMigrationHistory keeps tenant migration history in the platform database and imports the
// files an earlier release wrote under STORAGE_PATH. Those files are read for one more release,
// because during a rolling deploy the old pod keeps writing them. A file that holds no record is
// logged as an error and moved to STORAGE_PATH/quarantine/migrations; it never stops boot.
func buildMigrationHistory(ctx context.Context, cfg config.AppConfig, sqlStore storage.PlatformStore) (*service.MigrationHistory, error) {
	platform, ok := sqlStore.(*pgstore.Store)
	if !ok {
		return nil, fmt.Errorf("migration history needs the Postgres platform store, got %T", sqlStore)
	}
	history := service.NewMigrationHistory(pgstore.NewMigrationHistoryTable(platform), cfg.StoragePath)
	imported, err := history.ImportLegacy(ctx)
	if err != nil {
		return nil, err
	}
	if imported > 0 {
		log.Printf("Imported %d migration records from %s into the platform database", imported, cfg.StoragePath)
	}
	return history, nil
}
