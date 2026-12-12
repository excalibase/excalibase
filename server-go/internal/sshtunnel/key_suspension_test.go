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
