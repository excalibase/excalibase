//go:build integration

package postgres

import (
	"database/sql"
	"testing"
	"time"
)

const blockedWaitLimit = 5 * time.Second

// inFlight is a store call running in its own goroutine.
type inFlight struct {
	done chan struct{}
	err  error
}

func goRun(call func() error) *inFlight {
	run := &inFlight{done: make(chan struct{})}
	go func() {
		defer close(run.done)
		run.err = call()
	}()
	return run
}

// settle returns once the call has finished or some backend waits on a lock: the call is either
// through already or held up by the open transaction the test is holding.
func (r *inFlight) settle(t *testing.T, store *Store) {
	t.Helper()
	deadline := time.Now().Add(blockedWaitLimit)
	for time.Now().Before(deadline) {
		select {
		case <-r.done:
			return
		default:
		}
		var waiting int
		if err := store.db.QueryRow(`SELECT count(*) FROM pg_locks WHERE NOT granted`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting > 0 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("the call neither finished nor waited for a lock")
}

func (r *inFlight) result() error {
	<-r.done
	return r.err
}

func mustCommit(t *testing.T, tx *sql.Tx) {
	t.Helper()
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
}
