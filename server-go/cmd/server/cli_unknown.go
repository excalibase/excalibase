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

// refuseArguments answers a command that takes none and was given some, with exit status 2.
func refuseArguments(command string, args []string, stderr io.Writer) (int, bool) {
	if len(args) == 0 {
		return 0, false
	}
	_, _ = fmt.Fprintf(stderr, "%s takes no arguments, got %q\n\n%s", command, args[0], helpText())
	return 2, true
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
		if status, refused := refuseArguments("migrate", os.Args[2:], os.Stderr); refused {
			os.Exit(status)
		}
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
