//go:build integration

package service

import (
	"context"
	"database/sql"
	"net/url"
	"testing"

	tcexec "github.com/testcontainers/testcontainers-go/exec"

	"github.com/excalibase/provisioning-poc/internal/testutil"
)

// Ending the sessions still writing must end the customer's and spare the platform's own logins.
func TestEndingWritersSparesThePlatformsLogins(t *testing.T) {
	ctx := context.Background()
	pg, customer := startSmallDiskPostgres(t)
	password := testutil.FixturePassword("diskguard-auth")
	psql := func(statement string) {
		t.Helper()
		code, _, err := pg.Exec(ctx, []string{"psql", "-U", "postgres", "-d", "app", "-v", "ON_ERROR_STOP=1", "-c", statement}, tcexec.Multiplexed())
		if err != nil || code != 0 {
			t.Fatalf("%s: %d %v", statement, code, err)
		}
	}
	psql("CREATE ROLE auth_admin LOGIN PASSWORD '" + password + "'")
	psql("CREATE TABLE written (x int); GRANT ALL ON written TO auth_admin, excalibase_app")
	dsn, err := pg.ConnectionString(ctx, "sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	target, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	target.User = url.UserPassword("auth_admin", password)
	platform, err := sql.Open("postgres", target.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = platform.Close() })
	writing := func(db *sql.DB) *sql.Tx {
		t.Helper()
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO written VALUES (1)"); err != nil {
			t.Fatal(err)
		}
		return tx
	}
	signIn, theirs := writing(platform), writing(customer)
	defer func() { _ = theirs.Rollback() }()

	psql(endWritersSQL())

	if err := signIn.Commit(); err != nil {
		t.Errorf("the platform's login was ended: %v", err)
	}
	if _, err := theirs.ExecContext(ctx, "SELECT 1"); err == nil {
		t.Error("the customer's writing session was left running")
	}
}
