package main

import (
	"database/sql"
	"net/http"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/readiness"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/pkg/vault"
)

// newReadiness is what /readyz checks: the platform database, the in-process
// vault when this pod holds one, and the drain that shutdown starts.
func newReadiness(cfg config.AppConfig, sqlStore storage.PlatformStore, localVault *vault.Vault) *readiness.Checker {
	var vaultState readiness.VaultState
	if localVault != nil {
		vaultState = localVault
	}
	return readiness.New(probeConnection(sqlStore), vaultState, readinessOptions(cfg))
}

// probeConnection is the connection /readyz pings: the store's own, apart from
// the request pool, so a full pool does not read as a dead database.
func probeConnection(sqlStore storage.PlatformStore) readiness.Pinger {
	if probing, ok := sqlStore.(interface{ ProbeDB() *sql.DB }); ok {
		return probing.ProbeDB()
	}
	return sqlStore.DB()
}

// readinessOptions keeps a sealed pod ready under manual unseal: the operator
// opens the vault through the Service, so a pod that left it could not be opened.
func readinessOptions(cfg config.AppConfig) readiness.Options {
	return readiness.Options{SealedIsReady: cfg.VaultUnseal.Manual()}
}

// readyzHandler serves /readyz. With no checker it answers not ready: a probe
// nobody wired must not tell the Service this pod is fine.
func readyzHandler(ready *readiness.Checker) http.HandlerFunc {
	if ready == nil {
		return func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "readiness not configured", http.StatusServiceUnavailable)
		}
	}
	return ready.ServeHTTP
}
