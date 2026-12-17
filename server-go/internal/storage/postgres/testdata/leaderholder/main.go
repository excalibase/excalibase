// Command leaderholder is the "pod" of the dead-holder integration test: it
// opens the platform store exactly as provisioning does, takes one leader lock
// and holds it until it is killed. It is built by the test, never shipped.
package main

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"time"

	"github.com/excalibase/provisioning-poc/internal/storage/postgres"
)

func main() {
	if len(os.Args) != 3 {
		fmt.Fprintln(os.Stderr, "usage: leaderholder <key> <platform-db-url>")
		os.Exit(2)
	}
	key, err := strconv.ParseInt(os.Args[1], 10, 64)
	if err != nil {
		fmt.Fprintln(os.Stderr, "key:", err)
		os.Exit(2)
	}
	store, err := postgres.Open(os.Args[2], 5, false)
	if err != nil {
		fmt.Fprintln(os.Stderr, "open:", err)
		os.Exit(2)
	}
	_, got, err := store.LeaderLock(key).Acquire(context.Background())
	if err != nil || !got {
		fmt.Fprintln(os.Stderr, "acquire:", got, err)
		os.Exit(2)
	}
	fmt.Println("holding")
	time.Sleep(24 * time.Hour)
}
