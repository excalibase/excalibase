//go:build integration

package postgres

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/creditnotice"
)

func TestTheUsedUpNoticeStartsNoPauseClockAndIsReplacedOnce(t *testing.T) {
	store, org := zeroStore(t, "uu")
	fund(t, store, org, 1)
	drain(t, store, org)
	ctx := uncheckedCtx()
	notices, zero := NewCreditNoticeStore(store), NewCreditZeroStore(store)
	to := []string{"o@x.example.com"}
	if err := zero.MarkZero(ctx, org); err != nil {
		t.Fatal(err)
	}
	state, err := zero.Org(ctx, org)
	if err != nil || state.Since == nil {
		t.Fatalf("grace: %v %v", state, err)
	}
	first := notice(org, creditnotice.EventGraceStarted, *state.Since)
	first.Details.Services, first.Details.NothingToPause = nil, true

	// Two copies of the platform record it at the same moment: one event, one delivery.
	once(t, "recorded", func() (bool, error) { return notices.Create(ctx, first, to) })
	if at, err := zero.Warned(ctx, org, *state.Since); err != nil || at != nil {
		t.Fatalf("a notice that names no pause must not start the pause clock: %v %v", at, err)
	}
	d := claim(t, notices)
	if !d.Details.NothingToPause {
		t.Fatalf("claimed %+v", d)
	}
	if err := notices.Sent(ctx, d); err != nil {
		t.Fatal(err)
	}

	warning := notice(org, creditnotice.EventGraceStarted, *state.Since)
	once(t, "replaced", func() (bool, error) { return notices.Replace(ctx, warning, to) })
	if at, err := zero.Warned(ctx, org, *state.Since); err != nil || at == nil || time.Since(*at) > time.Minute {
		t.Fatalf("the pause warning starts the clock: %v %v", at, err)
	}
	if d = claim(t, notices); d.Details.NothingToPause || d.Attempts != 1 {
		t.Fatalf("the warning goes out once more, as a new mail: %+v", d)
	}
}

// once runs do four times at the same moment and wants it to take effect one time.
func once(t *testing.T, what string, do func() (bool, error)) {
	t.Helper()
	var made atomic.Int32
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if done, err := do(); err != nil {
				t.Error(err)
			} else if done {
				made.Add(1)
			}
		}()
	}
	wg.Wait()
	if made.Load() != 1 {
		t.Fatalf("%s %d times", what, made.Load())
	}
}

func claim(t *testing.T, notices *CreditNoticeStore) creditnotice.Delivery {
	t.Helper()
	d, ok, err := notices.ClaimNext(uncheckedCtx())
	if err != nil || !ok {
		t.Fatalf("claim: %v %v", ok, err)
	}
	return d
}

func TestOrgZeroSaysWhetherAnythingWouldPause(t *testing.T) {
	store, org := zeroStore(t, "uw")
	fund(t, store, org, 1)
	newDatabase(t, store, "proj-uw", org)
	drain(t, store, org)
	ctx := uncheckedCtx()
	for allowed, want := range map[int64]bool{0: true, 1 << 40: false} {
		zero := NewCreditZeroStore(store).WithAllowance(func(string) (int64, int64, bool) { return allowed, allowed, true })
		info, err := zero.OrgZero(ctx, org)
		if err != nil || info.WillPause == nil || *info.WillPause != want {
			t.Fatalf("allowance %d: %+v %v", allowed, info, err)
		}
	}
	// What runs cannot be read: the answer says nothing about a pause, and the rest still stands.
	addApp(t, store, "proj-uw", "app-broken", "ACTIVE", 1, time.Hour)
	if _, err := store.seed().Exec(`UPDATE apps SET doc = '"broken"'::jsonb WHERE id = 'app-broken'`); err != nil {
		t.Fatal(err)
	}
	zero := NewCreditZeroStore(store).WithAllowance(func(string) (int64, int64, bool) { return 0, 0, true })
	if info, err := zero.OrgZero(ctx, org); err != nil || !info.AtZero || info.WillPause != nil {
		t.Fatalf("unreadable holdings: %+v %v", info, err)
	}
}

// A database that is changing is counted but cannot be picked: above the allowance that is not "nothing pauses".
func TestOrgZeroPromisesNothingWhileADatabaseIsChanging(t *testing.T) {
	store, org := zeroStore(t, "uc")
	fund(t, store, org, 1)
	newDatabase(t, store, "proj-uc", org)
	drain(t, store, org)
	above := NewCreditZeroStore(store).WithAllowance(func(string) (int64, int64, bool) { return 1, 1, true })
	within := NewCreditZeroStore(store).WithAllowance(func(string) (int64, int64, bool) { return 1 << 40, 1 << 40, true })
	for _, status := range []string{"RESUMING", "PROVISIONING", "RESTORING", "UPGRADING"} {
		if _, err := store.seed().Exec(`UPDATE database_instances SET status = $2, updated_at = now() WHERE org_id = $1`, org, status); err != nil {
			t.Fatal(err)
		}
		if info, err := above.OrgZero(uncheckedCtx(), org); err != nil || info.WillPause != nil {
			t.Errorf("%s above: %+v %v", status, info, err)
		}
		if info, err := within.OrgZero(uncheckedCtx(), org); err != nil || info.WillPause == nil || *info.WillPause {
			t.Errorf("%s within: %+v %v", status, info, err)
		}
	}
}

func TestUsedUpFollowsTheBalanceAtOnce(t *testing.T) {
	store, org := zeroStore(t, "ub")
	fund(t, store, org, 1)
	drain(t, store, org)
	ctx := uncheckedCtx()
	notices := NewCreditNoticeStore(store)
	for balance, want := range map[int]bool{0: true, 5: false} {
		if _, err := store.seed().Exec(`UPDATE credit_accounts SET balance_micros = $2 WHERE org_id = $1`, org, balance); err != nil {
			t.Fatal(err)
		}
		if got, err := notices.UsedUp(ctx, org); err != nil || got != want {
			t.Fatalf("balance %d: %v %v", balance, got, err)
		}
	}
}

// A replace that dies between the event and its deliveries leaves the notice as it was.
func TestAReplaceThatFailsHalfwayChangesNothing(t *testing.T) {
	store, org := zeroStore(t, "uh")
	ctx := uncheckedCtx()
	notices := NewCreditNoticeStore(store)
	since := databaseNow(t, store).Truncate(time.Microsecond)
	first := notice(org, creditnotice.EventGraceStarted, since)
	first.Details.Services, first.Details.NothingToPause = nil, true
	if _, err := notices.Create(ctx, first, nil); err != nil {
		t.Fatal(err)
	}
	warning := notice(org, creditnotice.EventGraceStarted, since)
	// Postgres refuses a NUL byte in text, so the delivery insert fails after the event was updated.
	if replaced, err := notices.Replace(ctx, warning, []string{"bad\x00"}); err == nil || replaced {
		t.Fatalf("replaced %v %v", replaced, err)
	}
	kept, err := notices.Notices(ctx, org, since)
	if err != nil || !kept[creditnotice.EventGraceStarted].Details.NothingToPause {
		t.Fatalf("the notice changed: %+v %v", kept, err)
	}
	gone, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := notices.Replace(gone, warning, nil); err == nil {
		t.Fatal("a replace with no database answered as done")
	}
}
