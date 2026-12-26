//go:build integration || live

// Package pgstore provides an integration-test helper that returns a migrated
// *postgres.Store on a database of its own.
//
// It lives in its own package (rather than internal/testutil) so that the
// postgres package's own _test.go files — which import internal/testutil for
// fixture credentials — do not pull in a testutil -> postgres import cycle
// when their test binary is compiled.
package pgstore

import (
	"errors"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/storage/postgres"
	"github.com/excalibase/provisioning-poc/internal/testutil/pgtemplate"
)

var platform = pgtemplate.New(prepare)

func prepare(dsn string) error {
	store, err := postgres.New(dsn)
	if err != nil {
		return err
	}
	// Most tests seed projects for orgs they never create.
	return errors.Join(store.RelaxOrgGuardForTests(), store.Close())
}

// New returns a ready *postgres.Store on a fresh copy of the migrated platform
// database, dropped via t.Cleanup. Mirrors the postgres package's internal
// testStore helper so handler tests can share one Postgres harness.
func New(t *testing.T) *postgres.Store {
	t.Helper()
	store, _ := NewWithURL(t)
	return store
}

// NewWithURL is New and the connection string of the database, for a test that
// needs a second connection or a second store on it (a LISTEN, another replica).
func NewWithURL(t *testing.T) (*postgres.Store, string) {
	t.Helper()
	dsn := platform.Database(t)
	store, err := postgres.New(dsn)
	if err != nil {
		t.Fatalf("New postgres store: %v", err)
	}
	t.Cleanup(func() { store.Close() })
	return store, dsn
}

// Shutdown removes the server behind New; a package that uses New calls it from TestMain.
func Shutdown() { platform.Shutdown() }
