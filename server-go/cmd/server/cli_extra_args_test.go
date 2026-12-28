package main

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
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

// cliChild marks the child process of a test that runs the command itself.
const cliChild = "EXCALIBASE_TEST_CLI_CHILD"

// The command itself refuses, not only the helper: run in a child process, because a refusal exits.
func TestTheMigrateCommandExits2OnAnArgumentWithoutMigrating(t *testing.T) {
	if os.Getenv(cliChild) == "1" {
		os.Args = []string{"excalibase-provisioning", "migrate", "--bogus"}
		handleCLIArgs()
		os.Exit(0)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestTheMigrateCommandExits2OnAnArgumentWithoutMigrating$")
	cmd.Env = append(os.Environ(), cliChild+"=1")
	out, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 2 || !strings.Contains(string(out), "migrate takes no arguments") {
		t.Fatalf("%v: %s", err, out)
	}
}
