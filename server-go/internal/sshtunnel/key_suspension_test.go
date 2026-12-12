package sshtunnel

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

func churnEvent(keyID string) AuthEvent {
	event := goodEvent()
	event.Outcome, event.Reason, event.Count, event.KeyID = OutcomeKeyChurn, "churn", 1, keyID
	return event
}

// A churn suspension one bastion replica reports is held by the control
// plane, so every replica's next open of that key is refused, whichever
// replica the client reconnects to (review of PR 1003, item 2).
func TestReport_AChurnSuspensionRefusesTheKeyOnEveryReplica(t *testing.T) {
	r := newRig(t, roomy())
	now := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	r.svc.now = func() time.Time { return now }
	event := churnEvent(keyX)
	event.At = now
	if _, err := r.svc.Report(context.Background(), Report{Events: []AuthEvent{event}}); err != nil {
		t.Fatal(err)
	}
	if got := r.store.suspendedUntil(keyX); !got.Equal(now.Add(DefaultConfig().ChurnSuspension)) {
		t.Fatalf("suspended until %s, want 15 minutes on", got)
	}
	asked := r.decider.calls()
	if got := r.open(keyX, projectP); got.Allow || got.Reason != domain.SSHDenyKeySuspended {
		t.Fatalf("open of a suspended key: %+v, want refused as suspended", got)
	}
	if r.decider.calls() != asked {
		t.Fatal("a suspended key still cost an authorization")
	}
	if got := r.open(keyX2, projectP); !got.Allow {
		t.Fatalf("the user's other key was refused: %+v", got)
	}
	now = now.Add(DefaultConfig().ChurnSuspension)
	if got := r.open(keyX, projectP); !got.Allow {
		t.Fatalf("the key is still refused after its suspension: %+v", got)
	}
}

func TestDefaultConfigSuspendsAChurningKeyFifteenMinutes(t *testing.T) {
	if got := DefaultConfig().ChurnSuspension; got != 15*time.Minute {
		t.Fatalf("churn suspension = %s, want the plan's 15m", got)
	}
}

// A suspension that cannot be read refuses the open; one that cannot be
// written fails the report, so the bastion counts it as not delivered.
func TestKeySuspension_FailsClosed(t *testing.T) {
	r := newRig(t, roomy())
	r.store.failSusp = true
	if got := r.open(keyX, projectP); got.Allow || got.Reason != domain.SSHDenyUnavailable {
		t.Fatalf("open with the suspensions unreadable: %+v, want unavailable", got)
	}
	_, err := r.svc.Report(context.Background(), Report{Events: []AuthEvent{churnEvent(keyX)}})
	if !errors.Is(err, errStoreDown) {
		t.Fatalf("report with the suspension unwritable: %v, want the store's error", err)
	}
}

// Only a churn event suspends, and only the key it names.
func TestReport_OnlyChurnEventsSuspendKeys(t *testing.T) {
	r := newRig(t, roomy())
	failed := goodEvent()
	if _, err := r.svc.Report(context.Background(), Report{Events: []AuthEvent{failed}}); err != nil {
		t.Fatal(err)
	}
	if got := r.store.suspendedUntil(failed.KeyID); !got.IsZero() {
		t.Fatalf("a failed login suspended its key until %s", got)
	}
}

// A suspension runs from the churn event's minute, not from its delivery: the
// bastion resends one the control plane already took when the reply is lost,
// and the resend must not start the 15 minutes over (review of PR 1003, Low 1).
func TestReport_AResentChurnSuspensionIsNotExtended(t *testing.T) {
	r := newRig(t, roomy())
	minute := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	now := minute.Add(30 * time.Second)
	r.svc.now = func() time.Time { return now }
	event := churnEvent(keyX)
	event.At = minute
	want := minute.Add(DefaultConfig().ChurnSuspension)
	for _, delivered := range []time.Duration{30 * time.Second, 10 * time.Minute} {
		now = minute.Add(delivered)
		if _, err := r.svc.Report(context.Background(), Report{Events: []AuthEvent{event}}); err != nil {
			t.Fatal(err)
		}
		if got := r.store.suspendedUntil(keyX); !got.Equal(want) {
			t.Fatalf("delivered at +%s: suspended until %s, want %s", delivered, got, want)
		}
	}
}

// An event stamped ahead of the clock (within the allowed skew) is suspended
// from now, so a skewed bastion cannot lengthen a suspension.
func TestReport_AChurnSuspensionAheadOfTheClockRunsFromNow(t *testing.T) {
	r := newRig(t, roomy())
	now := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	r.svc.now = func() time.Time { return now }
	event := churnEvent(keyX)
	event.At = now.Add(time.Minute)
	if _, err := r.svc.Report(context.Background(), Report{Events: []AuthEvent{event}}); err != nil {
		t.Fatal(err)
	}
	if got := r.store.suspendedUntil(keyX); !got.Equal(now.Add(DefaultConfig().ChurnSuspension)) {
		t.Fatalf("suspended until %s, want 15 minutes from now", got)
	}
}

// One key can churn in two minutes or from two addresses in one batch; it is
// written once, until the later end.
func TestReport_AKeyChurningTwiceInABatchIsSuspendedOnceUntilTheLaterEnd(t *testing.T) {
	r := newRig(t, roomy())
	now := time.Date(2026, 12, 12, 10, 5, 0, 0, time.UTC)
	r.svc.now = func() time.Time { return now }
	early, late := churnEvent(keyX), churnEvent(keyX)
	early.At, late.At = now.Add(-3*time.Minute), now.Add(-time.Minute)
	late.ClientIP = "203.0.113.9"
	if _, err := r.svc.Report(context.Background(), Report{Events: []AuthEvent{late, early}}); err != nil {
		t.Fatal(err)
	}
	if got := r.store.suspendedUntil(keyX); !got.Equal(late.At.Add(DefaultConfig().ChurnSuspension)) {
		t.Fatalf("suspended until %s, want the later event's end", got)
	}
	if got := r.store.suspendWrites(); len(got) != 1 || len(got[0]) != 1 {
		t.Fatalf("suspension writes %v, want one write naming the key once", got)
	}
}

// A suspension that cannot be written fails the report, but the batch's
// failed logins are counted first: the bastion resends only the churn events,
// so a failure not counted now is never counted (review of PR 1003, Low 2).
func TestReport_AFailedSuspensionWriteStillCountsTheFailedLogins(t *testing.T) {
	r := newRig(t, roomy())
	r.store.failSusp = true
	failed := goodEvent()
	failed.Outcome, failed.Count = OutcomeAuthFailed, 4
	if _, err := r.svc.Report(context.Background(), Report{Events: []AuthEvent{failed, churnEvent(keyX)}}); !errors.Is(err, errStoreDown) {
		t.Fatalf("report with the suspension unwritable: %v, want the store's error", err)
	}
	if got := r.edge.failureCount(clientAddr + "/32"); got != 4 {
		t.Fatalf("counted %d failed logins, want 4", got)
	}
}

// A stuck failure count must not hold back the suspension write: the count
// has its own bound, and the failed logins it could not take are the guard's
// best-effort layer (review of PR 1003, Low 2).
func TestReport_AStuckCountDoesNotBlockAChurnSuspension(t *testing.T) {
	cfg := roomy()
	cfg.EdgeCountTimeout = 50 * time.Millisecond
	r := newRig(t, cfg)
	r.edge.block = true
	now := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	r.svc.now = func() time.Time { return now }
	churn := churnEvent(keyX)
	churn.At = now
	failed := goodEvent()
	failed.At = now
	started := time.Now()
	if _, err := r.svc.Report(context.Background(), Report{Events: []AuthEvent{failed, churn}}); err != nil {
		t.Fatal(err)
	}
	if took := time.Since(started); took > 2*time.Second {
		t.Fatalf("the report waited %s on a stuck count", took)
	}
	if got := r.store.suspendedUntil(keyX); !got.Equal(now.Add(cfg.ChurnSuspension)) {
		t.Fatalf("suspended until %s, want the full suspension", got)
	}
}
