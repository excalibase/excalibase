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
	key, err := strconv.ParseInt(os.Getenv("HOLD_KEY"), 10, 64)
	if err != nil {
		fmt.Fprintln(os.Stderr, "HOLD_KEY:", err)
		os.Exit(2)
	}
	store, err := postgres.Open(os.Getenv("PLATFORM_DB_URL"), 5, false)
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
