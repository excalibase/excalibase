//go:build integration

package accountdelete_test

import (
	"context"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/accountdelete"
)

const pendingRowSQL = `INSERT INTO account_deletions (user_id, status, requested_by, requested_at, due_at, cancel_hash, delete_now) VALUES ($1, 'pending', $2, now(), now() + $3::interval, NULLIF($4, ''), $5)`

// Only an account whose mailed cancel link still works is told it can be kept.
func TestAwaitingDeletionSaysWhetherTheAccountCanStillBeKept(t *testing.T) {
	cases := map[string]struct {
		requestedBy, due, cancelHash string
		deleteNow, suspended         bool
		want                         accountdelete.PendingKind
	}{
		"in the grace":             {"self", "7 days", "hash-1", false, false, accountdelete.PendingCancellable},
		"delete now":               {"self", "7 days", "", true, false, accountdelete.PendingFinal},
		"deleted by staff":         {"admin", "7 days", "", false, false, accountdelete.PendingFinal},
		"the grace is over":        {"self", "-1 second", "hash-2", false, false, accountdelete.PendingFinal},
		"suspended and pending":    {"self", "7 days", "hash-3", false, true, accountdelete.NotPending},
		"no deletion asked for it": {want: accountdelete.NotPending},
	}
	w := newWorld(t)
	n := 0
	for name, tc := range cases {
		n++
		id := "u-pending-" + string(rune('a'+n))
		w.user(id, "user")
		if tc.requestedBy != "" {
			w.exec(pendingRowSQL, id, tc.requestedBy, tc.due, tc.cancelHash, tc.deleteNow)
		}
		if tc.suspended {
			w.exec(`INSERT INTO abuse_suspensions (user_id, reason) VALUES ($1, 'test')`, id)
		}
		got, err := w.store.AwaitingDeletion(context.Background(), id)
		if err != nil || got != tc.want {
			t.Errorf("%s: got %v, %v; want %v", name, got, err, tc.want)
		}
	}
	// A lifted suspension owes a new link: the old one still works, however old the date (EXC-1134).
	w.user("u-pending-owed", "user")
	w.exec(pendingRowSQL, "u-pending-owed", "self", "-1 second", "hash-owed", false)
	w.exec(`UPDATE account_deletions SET link_owed = true WHERE user_id = 'u-pending-owed'`)
	if got, err := w.store.AwaitingDeletion(context.Background(), "u-pending-owed"); err != nil || got != accountdelete.PendingCancellable {
		t.Errorf("link owed: got %v, %v", got, err)
	}
}
