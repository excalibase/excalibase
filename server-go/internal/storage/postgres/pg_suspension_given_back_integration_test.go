//go:build integration

package postgres

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/adminconsole"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/testutil"
)

// accountRig is a database with one account that can be suspended.
func accountRig(t *testing.T) (string, *Store, *AdminConsole) {
	t.Helper()
	base := platformTemplate.Database(t)
	store, err := New(base)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	user := domain.User{ID: "u-gone", Username: "gone", Email: "gone@example.test", Role: "user", Active: true, PasswordHash: testutil.FixturePasswordHash()}
	if err := store.CreateUser(context.Background(), &user); err != nil {
		t.Fatal(err)
	}
	return base, store, NewAdminConsole(store.DB())
}

var goneSuspension = adminconsole.Suspension{UserID: "u-gone", Email: "gone@example.test", Reason: "abuse", Code: adminconsole.ReasonOther, At: time.Now()}

// The claims of the closing and of the opening row lose their answers and are given back while staff clicks: the click
// works, nothing waits for anything for good and no row stays held.
func TestTwoClaimsGivenBackBesideAClickNeverStayLocked(t *testing.T) {
	base, store, console := accountRig(t)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	ways, lanes := []*way{}, []*Store{}
	for range 2 {
		w := newWay(t, base, "COMMIT")
		away, err := NewWithMaxConns(w.dsn, 1)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = away.Close() })
		ways, lanes = append(ways, w), append(lanes, away)
	}
	for round := range 20 {
		giveBackBesideAClick(ctx, t, round, store, console, ways, lanes)
	}
}

func giveBackBesideAClick(ctx context.Context, t *testing.T, round int, store *Store, console *AdminConsole, ways []*way, lanes []*Store) {
	t.Helper()
	if _, err := store.db.ExecContext(ctx, `INSERT INTO due_work (kind, project_id, due_at, updated_at)
		SELECT k, 'u-gone', now() - interval '1 minute', now() FROM unnest(ARRAY['account_close', 'account_open']) k
		ON CONFLICT (kind, project_id) DO UPDATE SET due_at = excluded.due_at`); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i, kind := range []string{storage.DueAccountClose, storage.DueAccountOpen} {
		ways[i].armed.Store(true)
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := lanes[i].ClaimDueWork(ctx, kind+"#1", time.Now(), time.Hour, 5, []string{kind}); err == nil && !ways[i].armed.Load() {
				t.Errorf("round %d: the lost answer of %s is reported as success", round, kind)
			}
		}()
	}
	var err error
	if round%2 == 0 {
		err = console.Suspend(ctx, goneSuspension, nil)
	} else {
		err = console.Unsuspend(ctx, "u-gone")
	}
	wg.Wait()
	if err != nil {
		t.Fatalf("round %d: the click: %v", round, err)
	}
	if held, _ := heldRows(t, store); held != 0 {
		t.Fatalf("round %d: %d rows stay held", round, held)
	}
}

// An account deleted after its click leaves no row behind, once no step begun before the click can still land.
func TestTheRowOfAnAccountDeletedAfterItsClickGoesAway(t *testing.T) {
	for name, release := range map[string]bool{"suspended": false, "released": true} {
		t.Run(name, func(t *testing.T) {
			deletedAccountLeavesNoRow(t, release)
		})
	}
}

func deletedAccountLeavesNoRow(t *testing.T, release bool) {
	t.Helper()
	_, store, console := accountRig(t)
	ctx := context.Background()
	if err := console.Suspend(ctx, goneSuspension, nil); err != nil {
		t.Fatal(err)
	}
	if release {
		if err := console.Unsuspend(ctx, "u-gone"); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.DeleteUser(ctx, "u-gone"); err != nil {
		t.Fatal(err)
	}
	suspensions := adminconsole.NewSuspensionService(console, nil, store)
	suspensions.UseQueue(store, "one")
	left := func() (rows int) {
		if _, err := store.db.Exec(`UPDATE due_work SET due_at = clock_timestamp() - interval '1 second', keep_until = clock_timestamp() - interval '1 second' WHERE lease_owner IS NULL`); err != nil {
			t.Fatal(err)
		}
		suspensions.FinishUnsettled(ctx)
		if err := store.db.QueryRow(`SELECT count(*) FROM due_work WHERE kind LIKE 'account_%'`).Scan(&rows); err != nil {
			t.Fatal(err)
		}
		return rows
	}
	for deadline := time.Now().Add(time.Minute); left() != 0; time.Sleep(50 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("%d rows of a deleted account stay", left())
		}
	}
}
