package main

import (
	"fmt"
	"io"
)

// refuseUnknownCommand answers a first word the server does not know: it names
// the word, prints the help text and returns the exit status 2. Starting the
// server on a mistyped command hid the mistake behind an unrelated boot error.
func refuseUnknownCommand(word string, stderr io.Writer) int {
	_, _ = fmt.Fprintf(stderr, "unknown command %q\n\n%s", word, helpText())
	return 2
}
