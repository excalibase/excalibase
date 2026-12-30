//go:build integration

package pgkeepalive_test

import (
	"context"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/pgkeepalive"
)

// broke runs work and says how many breaks were counted over it.
func broke(work func()) uint64 {
	before := pgkeepalive.Breaks()
	work()
	return pgkeepalive.Breaks() - before
}

// EXC-1447: what ends a session is counted; an ordinary error and a cancelled statement are not.
func TestASessionTheServerEndsOrSilencesIsCountedAsABreak(t *testing.T) {
	limited, other := limitedPool(t)
	if n := broke(func() { _, _ = limited.Exec(`SELECT nothing FROM nowhere`) }); n != 0 {
		t.Errorf("a refused statement counted %d breaks", n)
	}
	// Giving up on a locked table cancels on a second socket, which the server closes: the session is fine.
	release := lock(t, other)
	if n := broke(func() { _ = count(limited) }); n != 0 {
		t.Errorf("a cancelled read counted %d breaks", n)
	}
	release()
	var session int
	if err := limited.QueryRow(`SELECT pg_backend_pid()`).Scan(&session); err != nil {
		t.Fatal(err)
	}
	go func() {
		time.Sleep(limit / 5)
		_, _ = other.Exec(`SELECT pg_terminate_backend($1)`, session)
	}()
	if broke(func() { _, _ = limited.Exec(`SELECT pg_sleep(1)`) }) == 0 {
		t.Error("a session the server ended under a statement was not counted")
	}
}

func TestALoginThatFailsIsCountedAndACallerThatLeftIsNot(t *testing.T) {
	refused, err := pgkeepalive.OpenDBWithReadLimit("postgres://u:p@127.0.0.1:1/d?sslmode=disable", limit)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = refused.Close() }()
	if broke(func() { _ = refused.Ping() }) == 0 {
		t.Error("a refused connection was not counted")
	}
	gone, cancel := context.WithCancel(context.Background())
	cancel()
	if n := broke(func() { _ = refused.PingContext(gone) }); n != 0 {
		t.Errorf("a caller that left counted %d breaks", n)
	}
}
