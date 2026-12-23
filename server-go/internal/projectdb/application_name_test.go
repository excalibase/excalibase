package projectdb

import (
	"strings"
	"testing"
)

// The reaper finds a dead migration's sessions by their application_name (EXC-1155).
func TestAConnectionStringCarriesTheApplicationNameOnlyWhenOneIsGiven(t *testing.T) {
	creds := map[string]string{"host": "db.example", "port": "5432", "username": "u", "password": "p", "database": "d"}
	named, err := DSNFor(creds, Overrides{SSLMode: "disable", ApplicationName: "excalibase-migration:m1"})
	if err != nil || !strings.Contains(named, "application_name='excalibase-migration:m1'") {
		t.Fatalf("dsn %q, %v", named, err)
	}
	plain, err := DSNFor(creds, Overrides{SSLMode: "disable"})
	if err != nil || strings.Contains(plain, "application_name") {
		t.Fatalf("dsn %q, %v", plain, err)
	}
}
