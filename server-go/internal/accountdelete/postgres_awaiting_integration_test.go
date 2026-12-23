//go:build integration

package accountdelete_test

import (
	"context"
	"testing"
)

func TestAwaitingDeletionOnlyWhileNothingElseHoldsTheAccount(t *testing.T) {
	w := newWorld(t)
	w.user(alice, "user")
	check := func(want bool, when string) {
		t.Helper()
		got, err := w.store.AwaitingDeletion(context.Background(), alice)
		if err != nil || got != want {
			t.Fatalf("%s: got %v, %v; want %v", when, got, err, want)
		}
	}
	check(false, "no deletion asked for")
	w.exec(`INSERT INTO account_deletions (user_id, status, requested_by, requested_at, due_at) VALUES ($1, 'pending', 'self', now(), now() + interval '7 days')`, alice)
	check(true, "queued for deletion")
	w.exec(`INSERT INTO abuse_suspensions (user_id, reason) VALUES ($1, 'test')`, alice)
	check(false, "also suspended")
}
