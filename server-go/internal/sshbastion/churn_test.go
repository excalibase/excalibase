package sshbastion

import (
	"context"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

const (
	churnKeyA = "sshk_churn_a"
	churnKeyB = "sshk_churn_b"
)

func defaultChurn(clock *lockedClock) *churnTracker {
	return newChurnTracker(churnSettings{shortOpen: 2 * time.Second, limit: 60, window: 5 * time.Minute, suspension: 15 * time.Minute}, clock.now)
}

// shortCloses records n forwards of keyID that each lasted held.
func shortCloses(tracker *churnTracker, clock *lockedClock, keyID string, n int, held time.Duration) bool {
	suspended := false
	for range n {
		opened := clock.now()
		if tracker.record(keyID, opened, opened.Add(held)) {
			suspended = true
		}
	}
	return suspended
}

func TestSixtyShortForwardsAreAllowedAndTheSixtyFirstSuspendsTheKey(t *testing.T) {
	clock := newLockedClock()
	tracker := defaultChurn(clock)
	if shortCloses(tracker, clock, churnKeyA, 60, 0) || tracker.suspended(churnKeyA) {
		t.Fatal("60 short forwards suspended the key")
	}
	if !shortCloses(tracker, clock, churnKeyA, 1, 0) || !tracker.suspended(churnKeyA) {
		t.Fatal("the 61st short forward did not suspend the key")
	}
	if tracker.suspended(churnKeyB) {
		t.Fatal("another key was suspended")
	}
}

func TestOnlyForwardsShorterThanTwoSecondsCount(t *testing.T) {
	clock := newLockedClock()
	tracker := defaultChurn(clock)
	if shortCloses(tracker, clock, churnKeyA, 100, 2*time.Second) {
		t.Fatal("forwards that lasted 2 s counted as churn")
	}
	if !shortCloses(tracker, clock, churnKeyA, 61, 2*time.Second-time.Millisecond) {
		t.Fatal("forwards a millisecond under 2 s did not count")
	}
}

func TestShortForwardsOutsideTheWindowDoNotCount(t *testing.T) {
	clock := newLockedClock()
	tracker := defaultChurn(clock)
	shortCloses(tracker, clock, churnKeyA, 60, 0)
	clock.advance(5 * time.Minute)
	if shortCloses(tracker, clock, churnKeyA, 1, 0) {
		t.Fatal("forwards from 5 minutes ago still counted")
	}
}

func TestASuspensionLastsFifteenMinutes(t *testing.T) {
	clock := newLockedClock()
	tracker := defaultChurn(clock)
	shortCloses(tracker, clock, churnKeyA, 61, 0)
	clock.advance(15*time.Minute - time.Nanosecond)
	if !tracker.suspended(churnKeyA) {
		t.Fatal("the suspension ended early")
	}
	clock.advance(time.Nanosecond)
	if tracker.suspended(churnKeyA) {
		t.Fatal("the suspension outlasted 15 minutes")
	}
}

func TestTheChurnTrackerForgetsQuietKeys(t *testing.T) {
	clock := newLockedClock()
	tracker := defaultChurn(clock)
	for i := range 50 {
		shortCloses(tracker, clock, sessionID(i), 1, 0)
	}
	clock.advance(time.Hour)
	shortCloses(tracker, clock, churnKeyA, 1, 0)
	if got := tracker.tracked(); got != 1 {
		t.Fatalf("tracked keys = %d, want only the one seen within the window", got)
	}
}

// End to end: a churning key is refused without a control-plane call and the
// suspension is reported; the same user's other key still opens, because a
// churn suspension never reaches the user.
func TestAChurningKeyIsSuspendedAloneAndReported(t *testing.T) {
	clock, auth := newLockedClock(), &seqAuthorizer{}
	h := startBastionWith(t, allowAll(), bastionSetup{authorizer: auth, configure: func(c *Config) {
		c.now = clock.now
		c.ChurnLimit = 3
	}})
	churner := h.login(t, newEd25519Signer(t), churnKeyA)
	for i := range 4 {
		ch := mustForward(t, churner)
		_ = ch.Close()
		want := i + 1
		if !eventually(func() bool { return len(h.reports.sent()) == want }) {
			t.Fatalf("close %d was not reported", want)
		}
	}
	before := auth.callCount()
	_, err := openForwardChannel(churner)
	assertOpenRejected(t, err, ssh.Prohibited)
	if auth.callCount() != before {
		t.Fatal("a suspended key's open reached the control plane")
	}
	other := h.login(t, newEd25519Signer(t), churnKeyB)
	mustForward(t, other)
	h.server.flushEvents(context.Background())
	churned := h.events.withOutcome(outcomeKeyChurn)
	if len(churned) != 1 || churned[0].KeyID != churnKeyA || churned[0].Reason != reasonChurn || churned[0].Count != 1 {
		t.Fatalf("churn events = %+v, want one for key A", churned)
	}
}
