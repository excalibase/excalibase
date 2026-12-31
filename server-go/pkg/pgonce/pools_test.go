package pgonce_test

import (
	"database/sql"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/pgkeepalive"
	"github.com/excalibase/provisioning-poc/internal/projectdb"
	"github.com/excalibase/provisioning-poc/pkg/pgonce/pgoncetest"
)

func TestTheServersDriverSendsOnce(t *testing.T) {
	t.Run("platform", func(t *testing.T) {
		pgoncetest.Check(t, pgoncetest.DSN("disable"), true, func(dsn string) (*sql.DB, error) { return pgkeepalive.OpenDBWithReadLimit(dsn, 4*time.Second) })
	})
	t.Run("customer", func(t *testing.T) {
		pgoncetest.Check(t, pgoncetest.DSN("disable"), false, func(dsn string) (*sql.DB, error) { return projectdb.OpenPostgres(dsn, 10*time.Second) })
	})
}
