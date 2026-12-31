//go:build integration

package pgkeepalive_test

import (
	"context"
	"database/sql"
	"errors"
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

// endUnderAStatement ends session as soon as the server says it is running its pg_sleep.
func endUnderAStatement(other *sql.DB, session int) error {
	const end = `SELECT count(pg_terminate_backend(pid)) FROM pg_stat_activity
		WHERE pid = $1 AND state = 'active' AND query LIKE 'SELECT pg_sleep%'`
	for deadline := time.Now().Add(time.Minute); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		var ended int
		if err := other.QueryRow(end, session).Scan(&ended); err != nil || ended == 1 {
			return err
		}
	}
	return errors.New("the statement was never seen under way")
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
	ended := make(chan error, 1)
	go func() { ended <- endUnderAStatement(other, session) }()
	// The statement stays under way until it is ended; the sleep is never waited out.
	if broke(func() { _, _ = limited.Exec(`SELECT pg_sleep(60)`) }) == 0 {
		t.Error("a session the server ended under a statement was not counted")
	}
	if err := <-ended; err != nil {
		t.Error(err)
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
