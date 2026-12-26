//go:build integration

package service

import (
	"testing"

	pgstore "github.com/excalibase/provisioning-poc/internal/storage/postgres"
	platformdbtest "github.com/excalibase/provisioning-poc/internal/testutil/pgstore"
)

// startPlatformPostgres returns a store on a migrated platform database of the test's own.
func startPlatformPostgres(t *testing.T) *pgstore.Store {
	t.Helper()
	return platformdbtest.New(t)
}
