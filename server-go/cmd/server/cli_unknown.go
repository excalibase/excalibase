package main

import (
	"fmt"
	"io"
	"os"
)

// refuseUnknownCommand answers a first word the server does not know: it names
// the word, prints the help text and returns the exit status 2. Starting the
// server on a mistyped command hid the mistake behind an unrelated boot error.
func refuseUnknownCommand(word string, stderr io.Writer) int {
	_, _ = fmt.Fprintf(stderr, "unknown command %q\n\n%s", word, helpText())
	return 2
}

// handleCLIArgs processes CLI subcommands. Returns true if a subcommand was handled.
func handleCLIArgs() bool {
	if len(os.Args) <= 1 {
		return false
	}
	switch os.Args[1] {
	case "reset-password":
		resetPasswordCLI()
		return true
	case "recover-instances":
		recoverInstancesCLI()
		return true
	case "vault":
		vaultCLI()
		return true
	case "trust-backfill":
		trustBackfillCLI()
		return true
	case "migrate":
		migrateCLI()
		return true
	case "tenants":
		os.Exit(tenantsCLI(os.Args[2:]))
	case "app-registry":
		os.Exit(appRegistryCLI(os.Args[2:]))
	case "help", "--help", "-h":
		printHelp()
		return true
	default:
		os.Exit(refuseUnknownCommand(os.Args[1], os.Stderr))
	}
	return false
}
