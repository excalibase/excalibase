//go:build integration

package projectdb

import (
	"context"
	"database/sql"
	"maps"
	"testing"

	"github.com/go-sql-driver/mysql"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// Another replica reset the admin password: this replica's pool still holds the
// old one, and must read the vault again when the server refuses it.
func TestOpenMySQL_APoolOpenedBeforeAResetElsewhereStillLogsIn(t *testing.T) {
	server := startProvisionedMySQL(t)
	o := NewOpener(testStore(t, &domain.DatabaseInstance{ProjectID: "proj_my", Status: "ACTIVE", DBType: domain.MySQL}), server.vault, Overrides{}, PoolLimits{})
	t.Cleanup(o.Close)
	ctx := context.Background()

	db, err := o.OpenMySQL(ctx, "proj_my", false)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	queryOnce(t, db)

	rotateAdminElsewhere(t, server, "admin-pw-2")
	// The rotation ends the sessions opened with the old password.
	db.SetMaxIdleConns(0)

	queryOnce(t, db)
	// A script pool opened before the reset is covered the same way.
	script, err := o.OpenMySQL(ctx, "proj_my", true)
	if err != nil {
		t.Fatalf("open script pool: %v", err)
	}
	queryOnce(t, script)
}

func queryOnce(t *testing.T, db *sql.DB) {
	t.Helper()
	var one int
	if err := db.QueryRowContext(context.Background(), "SELECT 1").Scan(&one); err != nil {
		t.Fatalf("query: %v", err)
	}
}

// rotateAdminElsewhere changes the admin password on the server and in the
// vault without telling the opener, as a reset served by another replica does.
func rotateAdminElsewhere(t *testing.T, server mysqlServer, password string) {
	t.Helper()
	config := mysql.NewConfig()
	config.Net, config.Addr, config.User, config.Passwd = "tcp", server.host+":"+server.port, "root", "root-pw"
	connector, err := mysql.NewConnector(config)
	if err != nil {
		t.Fatal(err)
	}
	root := sql.OpenDB(connector)
	defer root.Close()
	if _, err := root.ExecContext(context.Background(), "ALTER USER 'admin'@'%' IDENTIFIED BY '"+password+"'"); err != nil {
		t.Fatalf("alter admin: %v", err)
	}
	const path = "projects/proj_my/credentials/admin"
	record := maps.Clone(server.vault.data[path])
	record["password"] = password
	server.vault.data[path] = record
}
