//go:build integration

package accountdelete_test

import (
	"context"
	"testing"
	"time"
)

func (w *world) waitForALockWait() {
	w.t.Helper()
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if w.count(`SELECT count(*) FROM pg_stat_activity WHERE wait_event_type = 'Lock'`) > 0 {
			return
		}
	}
	w.t.Fatal("no session waited on a lock")
}

// The undo of an address change locks a service account's keys, then the tokens; a deletion must take them in the
// same order, or the two deadlock. Held up on a key, the deletion must not yet hold the account's tokens.
func TestPostgres_RequestLocksTheServiceAccountKeysBeforeTheTokens(t *testing.T) {
	w := newWorld(t)
	seedTeam(w)
	holder, err := w.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback() }()
	if _, err := holder.Exec(`SELECT 1 FROM service_account_keys WHERE key_id = 'EXSKALICE' FOR UPDATE`); err != nil {
		t.Fatal(err)
	}

	done := make(chan error, 1)
	go func() {
		_, err := w.store.RequestDeletion(context.Background(), selfRequest(baseTime))
		done <- err
	}()
	w.waitForALockWait()

	probe, err := w.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = probe.Rollback() }()
	if _, err := probe.Exec(`SELECT 1 FROM access_tokens WHERE token_hash = 'tok-alice-pat' FOR UPDATE NOWAIT`); err != nil {
		t.Fatalf("the deletion holds the account's tokens while it waits on a service account key: %v", err)
	}
	_ = probe.Rollback()
	if err := holder.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatalf("the deletion failed: %v", err)
	}
	if got := w.count(`SELECT count(*) FROM access_tokens WHERE user_id = $1`, alice); got != 0 {
		t.Fatalf("%d of the account's tokens survived the deletion", got)
	}
}
