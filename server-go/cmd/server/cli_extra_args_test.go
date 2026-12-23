package main

import (
	"bytes"
	"strings"
	"testing"
)

// `migrate` takes nothing after it: running the migrations although the line asked for something else
// hides the mistake (EXC-906).
func TestMigrateRefusesWhatItDoesNotTake(t *testing.T) {
	var out bytes.Buffer
	status, refused := refuseArguments("migrate", []string{"--bogus"}, &out)
	if !refused || status != 2 || !strings.Contains(out.String(), `migrate takes no arguments, got "--bogus"`) {
		t.Fatalf("status %d, refused %v: %q", status, refused, out.String())
	}
	if _, refused := refuseArguments("migrate", nil, &out); refused {
		t.Fatal("a plain migrate must run")
	}
}

func TestHelpNamesThePlatformDatabaseNotSQLite(t *testing.T) {
	if strings.Contains(helpText(), "SQLite") {
		t.Fatal("the platform database is PostgreSQL")
	}
}
