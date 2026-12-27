// Package heldcommit waits for a test server to hold its commits for a standby.
package heldcommit

import (
	"context"
	"database/sql"
	"testing"
	"time"
)

// longerThanACommit is how long a commit has to stay unanswered to count as held; a slow machine must not.
const longerThanACommit = 2 * time.Second

// Await returns once a commit on db waits for the standby: a reload of synchronous_standby_names answers before the
// server has taken the setting over, and a commit in between is not held. db needs the right to create a table. The
// probe's commit is given up, so a test that ends a backend must pick it by its own statement, not by the wait alone.
func Await(t testing.TB, db *sql.DB) {
	t.Helper()
	for range 100 {
		ctx, cancel := context.WithTimeout(context.Background(), longerThanACommit)
		_, err := db.ExecContext(ctx, "CREATE TABLE IF NOT EXISTS held_probe (id int); INSERT INTO held_probe VALUES (1)")
		held := ctx.Err() != nil
		cancel()
		if held {
			return
		}
		if err != nil {
			t.Fatalf("probe a commit: %v", err)
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("no commit was held after the reload")
}
