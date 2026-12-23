package main

import (
	"context"
	"log"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/metrics"
	"github.com/excalibase/provisioning-poc/internal/storage"
	pgstore "github.com/excalibase/provisioning-poc/internal/storage/postgres"
)

// buildPlatformStore opens the PostgreSQL platform store. The platform is
// Postgres-only (self-hosted runs the same CNPG platform-db as cloud), so
// PLATFORM_DB_URL is always required.
func buildPlatformStore(cfg config.AppConfig) storage.PlatformStore {
	if cfg.PlatformDBURL == "" {
		log.Fatal("PLATFORM_DB_URL (PostgreSQL connection string) is required")
	}
	pgStore, err := pgstore.Open(cfg.PlatformDBURL, cfg.PlatformDBMaxConns, cfg.MigrationsAtBoot)
	if err != nil {
		log.Fatalf("Failed to init Postgres platform store: %v", err)
	}
	if err := checkConnectionBudget(context.Background(), pgStore.DB(), cfg.PlatformDBMaxConns, cfg.ProvisioningReplicas, listenerConnections(cfg)); err != nil {
		_ = pgStore.Close()
		log.Fatalf("Platform database connections: %v", err)
	}
	if err := metrics.RegisterPoolStats(pgStore.DB(), "platform"); err != nil {
		log.Printf("platform pool metrics: %v", err)
	}
	log.Println("Using PostgreSQL platform store")
	return pgStore
}
