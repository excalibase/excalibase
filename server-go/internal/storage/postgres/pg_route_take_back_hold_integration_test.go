//go:build integration

package postgres

import (
	"database/sql"
	"fmt"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/storage"
)

// Staff hold a delete, the customer takes it back and asks for it again: the hold stays and no server takes the new delete.
func TestAHoldOutlivesTheTakeBackOfTheQueue(t *testing.T) {
	r := routeStore(t)
	r.mustSay("delete", "p", "PENDING_DELETION")
	r.hold("p", true)
	if err := r.inTx(t.Context(), func(tx *sql.Tx) error {
		back, err := TakeBackRouteTx(t.Context(), tx, "p", "delete", storage.NoReturnStep)
		if err != nil || !back {
			return fmt.Errorf("not taken back: %v %w", back, err)
		}
		_, err = tx.Exec(`UPDATE database_instances SET status = 'PAUSED' WHERE project_id = 'p'`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if held, err := r.RefusesDelete(t.Context(), "p"); !held || err != nil {
		t.Errorf("after the take-back: held %v, %v", held, err)
	}
	r.mustSay("delete", "p", "PENDING_DELETION", "*")
	if got := r.claimed("a#1", 8); len(got) != 0 {
		t.Errorf("staff never let it go, and a server took the project's next delete: %+v", got)
	}
	r.hold("p", false)
	if got := r.claimed("a#2", 8); len(got) != 1 || got[0].Route != "delete" || len(got[0].Done) != 0 {
		t.Errorf("let go, claimed %+v, want the new delete from its first step", got)
	}
}

// A take-back of a job nobody holds removes it, as before.
func TestATakeBackOfAJobNobodyHoldsRemovesIt(t *testing.T) {
	r := routeStore(t)
	r.mustSay("delete", "p", "PENDING_DELETION")
	if err := r.inTx(t.Context(), func(tx *sql.Tx) error {
		back, err := TakeBackRouteTx(t.Context(), tx, "p", "delete", storage.NoReturnStep)
		if err != nil || !back {
			return fmt.Errorf("not taken back: %v %w", back, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if open, err := r.OpenRoute(t.Context(), "p"); open || err != nil {
		t.Errorf("after the take-back: open %v, %v", open, err)
	}
}
