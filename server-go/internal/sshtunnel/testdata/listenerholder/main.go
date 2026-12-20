// Command listenerholder is the "pod" of the dead-peer integration test: it
// opens the SSH tunnel listener exactly as provisioning does and reports what it
// sees. It is built by the test, never shipped.
package main

import (
	"fmt"
	"os"

	"github.com/excalibase/provisioning-poc/internal/sshtunnel"
)

func main() {
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: listenerholder <platform-db-url>")
		os.Exit(2)
	}
	listener := sshtunnel.NewListener(os.Args[1])
	if err := sshtunnel.Listen(listener); err != nil {
		fmt.Fprintln(os.Stderr, "listen:", err)
		os.Exit(2)
	}
	fmt.Println("listening")
	for note := range listener.NotificationChannel() {
		if note == nil {
			fmt.Println("missed") // the pusher records a resync on this
			continue
		}
		fmt.Println("note", note.Extra)
	}
}
