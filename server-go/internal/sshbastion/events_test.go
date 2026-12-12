package sshbastion

import (
	"context"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

func failLogin(t *testing.T, h *harness, signers ...ssh.Signer) {
	t.Helper()
	if _, err := h.dial(t, h.clientConfig(ssh.PublicKeys(signers...))); err == nil {
		t.Fatal("an unregistered key logged in")
	}
}

func failedFrom(h *harness) []EventReport {
	h.server.flushEvents(context.Background())
	return h.events.withOutcome(outcomeAuthFailed)
}

// A failure is a connection that ended without logging in, counted per
// address per minute; the keys it probed do not count one each, so a client
// with many agent keys does not ban itself.
func TestAFailedLoginIsOneEventPerConnectionNotPerKeyTried(t *testing.T) {
	clock := newLockedClock()
	h := startBastionWith(t, allowAll(), withLimits(withClock(clock)))
	failLogin(t, h, newEd25519Signer(t), newEd25519Signer(t), newEd25519Signer(t))
	failLogin(t, h, newEd25519Signer(t))
	failed := waitForFailures(t, h, 2)
	total := 0
	for _, event := range failed {
		total += event.Count
		if event.ClientIP != "127.0.0.1" || event.Reason != reasonNoLogin || event.KeyID != "" || event.Fingerprint != "" {
			t.Fatalf("event = %+v", event)
		}
		if !event.At.Equal(clock.now().Truncate(time.Minute)) {
			t.Fatalf("event minute = %s, want %s", event.At, clock.now().Truncate(time.Minute))
		}
	}
	if total != 2 {
		t.Fatalf("failures = %d over %+v, want one per connection", total, failed)
	}
}

// Events of one address in one minute fold into one count until sent.
func TestEventsOfOneAddressAndMinuteFold(t *testing.T) {
	clock := newLockedClock()
	s := newBareServer(t, withClock(clock))
	for range 3 {
		s.events.add(eventKey{outcome: outcomeAuthFailed, reason: reasonNoLogin, clientIP: "203.0.113.7"}, clock.now())
	}
	events := s.events.take()
	if len(events) != 1 || events[0].Count != 3 {
		t.Fatalf("events = %+v, want one count of 3", events)
	}
}

func waitForFailures(t *testing.T, h *harness, want int) []EventReport {
	t.Helper()
	var failed []EventReport
	ok := eventually(func() bool {
		failed = failedFrom(h)
		total := 0
		for _, event := range failed {
			total += event.Count
		}
		return total >= want
	})
	if !ok {
		t.Fatalf("failures reported = %+v, want %d in all", failed, want)
	}
	return failed
}

func TestASuccessfulLoginReportsNoFailure(t *testing.T) {
	h := startBastionWith(t, allowAll(), withLimits(withClock(newLockedClock())))
	client := h.login(t, newEd25519Signer(t), "sshk_ok")
	_ = client.Close()
	failLogin(t, h, newEd25519Signer(t))
	failed := waitForFailures(t, h, 1)
	if len(failed) != 1 || failed[0].Count != 1 {
		t.Fatalf("a good login was counted as failed: %+v", failed)
	}
}

func TestFailuresInDifferentMinutesAreSeparateEvents(t *testing.T) {
	clock := newLockedClock()
	s := newBareServer(t, withClock(clock))
	s.events.add(eventKey{outcome: outcomeAuthFailed, reason: reasonNoLogin, clientIP: "203.0.113.7"}, clock.now())
	clock.advance(time.Minute)
	s.events.add(eventKey{outcome: outcomeAuthFailed, reason: reasonNoLogin, clientIP: "203.0.113.7"}, clock.now())
	events := s.events.take()
	if len(events) != 2 {
		t.Fatalf("events = %+v, want one per minute", events)
	}
}

// The tally is bounded: past its size a new address is dropped and counted,
// while an address already held still counts up.
func TestTheEventTallyIsBounded(t *testing.T) {
	clock := newLockedClock()
	s := newBareServer(t, func(c *Config) {
		c.now = clock.now
		c.MaxPendingEvents = 2
	})
	for _, ip := range []string{"203.0.113.1", "203.0.113.2", "203.0.113.3", "203.0.113.1"} {
		s.events.add(eventKey{outcome: outcomeAuthFailed, reason: reasonNoLogin, clientIP: ip}, clock.now())
	}
	if got := s.Stats().DroppedEvents; got != 1 {
		t.Fatalf("dropped events = %d, want 1", got)
	}
	total := 0
	for _, event := range s.events.take() {
		total += event.Count
	}
	if total != 3 {
		t.Fatalf("held counts = %d, want 3", total)
	}
}

func TestAFailedEventSendIsCounted(t *testing.T) {
	clock := newLockedClock()
	events := &fakeEvents{fail: errTestDown}
	s := newBareServer(t, func(c *Config) {
		c.now = clock.now
		c.Events = events
	})
	s.events.add(eventKey{outcome: outcomeAuthFailed, reason: reasonNoLogin, clientIP: "203.0.113.7"}, clock.now())
	s.flushEvents(context.Background())
	if got := s.Stats().FailedEvents; got != 1 {
		t.Fatalf("failed events = %d, want 1", got)
	}
}

// A churn suspension is what makes every replica refuse the key, so a send
// that fails keeps it for the next flush; failed logins are not kept.
func TestAChurnSuspensionSurvivesAFailedSend(t *testing.T) {
	clock := newLockedClock()
	events := &fakeEvents{fail: errTestDown}
	s := newBareServer(t, func(c *Config) {
		withClock(clock)(c)
		c.Events = events
	})
	s.events.add(eventKey{outcome: outcomeKeyChurn, reason: reasonChurn, keyID: "sshk_churny", clientIP: "203.0.113.7"}, clock.now())
	s.events.add(eventKey{outcome: outcomeAuthFailed, reason: reasonNoLogin, clientIP: "203.0.113.8"}, clock.now())
	s.flushEvents(context.Background())
	events.mu.Lock()
	events.fail = nil
	events.mu.Unlock()
	s.flushEvents(context.Background())
	if got := events.withOutcome(outcomeKeyChurn); len(got) != 1 || got[0].KeyID != "sshk_churny" {
		t.Fatalf("churn events after a failed send = %+v, want the suspension sent again", got)
	}
	if got := events.withOutcome(outcomeAuthFailed); len(got) != 0 {
		t.Fatalf("failed logins were kept past a failed send: %+v", got)
	}
}

// A suspension that would have ended is not sent again: it would only be
// refused as stale, with the whole batch it rides in.
func TestAChurnSuspensionIsNotHeldPastItsLength(t *testing.T) {
	clock := newLockedClock()
	events := &fakeEvents{fail: errTestDown}
	s := newBareServer(t, func(c *Config) {
		withClock(clock)(c)
		c.Events = events
	})
	s.events.add(eventKey{outcome: outcomeKeyChurn, reason: reasonChurn, keyID: "sshk_churny", clientIP: "203.0.113.7"}, clock.now())
	clock.advance(s.bans.churn.suspension + time.Minute)
	s.flushEvents(context.Background())
	if held := s.events.take(); len(held) != 0 {
		t.Fatalf("an ended suspension is still held: %+v", held)
	}
}
