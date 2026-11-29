package main

import (
	"log"
	"os"
	"strings"

	"github.com/excalibase/provisioning-poc/internal/config"
	pgstore "github.com/excalibase/provisioning-poc/internal/storage/postgres"
)

// migrateCLI handles `migrate`: run the platform migrations and exit. The
// Helm chart runs it as a pre-upgrade Job so a bad migration stops the release
// before any pod changes (EXC-906). It needs only PLATFORM_DB_URL.
func migrateCLI() {
	cfg := config.Load()
	os.Exit(migrateExitCode(cfg.PlatformDBURL, pgstore.Migrate))
}

// migrateExitCode runs the migrations against url and returns the process exit code.
func migrateExitCode(url string, migrate func(string) error) int {
	if url == "" {
		log.Print("migrate: PLATFORM_DB_URL (PostgreSQL connection string) is required")
		return 1
	}
	if err := migrate(url); err != nil {
		log.Printf("migrate: %v", err)
		return 1
	}
	log.Print("migrate: the platform schema is up to date")
	return 0
}

func commandListed(name string) bool {
	return strings.Contains(helpText(), "\n  "+name+" ")
}
