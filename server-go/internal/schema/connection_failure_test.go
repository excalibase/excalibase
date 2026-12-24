package schema

import (
	"context"
	"database/sql"
	"net"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/dbconn"
)

// closedAddress is a loopback address nothing listens on.
func closedAddress(t *testing.T) (host, port string) {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := l.Addr().String()
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	host, port, err = net.SplitHostPort(address)
	if err != nil {
		t.Fatal(err)
	}
	return host, port
}

// EXC-1070: with the database down the SQL editor showed the driver's dial error.
func TestSQLEditorSaysADownDatabaseIsNotReachable(t *testing.T) {
	host, port := closedAddress(t)
	pg, err := sql.Open("postgres", "host="+host+" port="+port+" user=u dbname=d sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	my, err := sql.Open("mysql", "u:p@tcp("+net.JoinHostPort(host, port)+")/d")
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	results := map[string]QueryResult{
		"postgres":           NewIntrospector().ExecuteQuery(ctx, pg, "SELECT 1"),
		"postgres read-only": NewIntrospector().ExecuteReadOnlyQuery(ctx, pg, "SELECT 1"),
		"mysql":              NewMySQLCatalog().ExecuteQuery(ctx, my, "SELECT 1"),
		"mysql read-only":    NewMySQLCatalog().ExecuteReadOnlyQuery(ctx, my, "SELECT 1"),
	}
	for name, got := range results {
		if got.Error != dbconn.NotRun {
			t.Errorf("%s: error = %q", name, got.Error)
		}
	}
}
