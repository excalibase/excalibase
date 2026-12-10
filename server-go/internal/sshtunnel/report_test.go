package sshtunnel

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

const realFingerprint = "SHA256:47DEQpj8HBSa+/TImW+5JCeuQeRkm5NMpJWZG3hSuFU"

func goodEvent() AuthEvent {
	return AuthEvent{At: time.Now().Add(-time.Minute), Outcome: OutcomeAuthFailed, Reason: "bad_signature",
		Fingerprint: realFingerprint, KeyID: keyX, ClientIP: clientAddr, Count: 3}
}

func TestReport_RecordsClosesAndEvents(t *testing.T) {
	r := newRig(t, roomy())
	opened := r.open(keyX, projectP)
	event := goodEvent()
	dropped, err := r.svc.Report(context.Background(), Report{
		Closes: []Close{{SessionID: opened.SessionID, BytesIn: 10, BytesOut: 20, Reason: "idle"}},
		Events: []AuthEvent{event},
	})
	if err != nil || dropped != 0 {
		t.Fatalf("dropped %d, %v", dropped, err)
	}
	if got := r.store.closes[opened.SessionID]; got.BytesIn != 10 || got.BytesOut != 20 || got.Reason != "idle" {
		t.Fatalf("close %+v", got)
	}
	events := r.store.eventList()
	if len(events) != 1 {
		t.Fatalf("events %+v", events)
	}
	if !events[0].At.Equal(event.At.Truncate(time.Minute)) || events[0].Count != 3 || events[0].Reason != "bad_signature" {
		t.Fatalf("event %+v: its time is kept to the minute", events[0])
	}
	if r.store.capCalled != roomy().AuthEventsPerMinute {
		t.Fatalf("cap %d", r.store.capCalled)
	}
}

func TestReport_RefusesAMalformedEntry(t *testing.T) {
	good, _ := NewSessionID()
	closes := map[string]Close{
		"session id":     {SessionID: "sshs_x", Reason: "idle"},
		"negative bytes": {SessionID: good, BytesIn: -1, Reason: "idle"},
		"reason":         {SessionID: good, Reason: "Idle\n"},
		"no reason":      {SessionID: good},
	}
	for name, c := range closes {
		r := newRig(t, roomy())
		if _, err := r.svc.Report(context.Background(), Report{Closes: []Close{c}}); !errors.Is(err, ErrBadReport) {
			t.Errorf("close %s: %v", name, err)
		}
	}
	events := map[string]func(*AuthEvent){
		// Only the control plane records a refused open; the bastion cannot claim one.
		"refused-open outcome": func(e *AuthEvent) { e.Outcome = OutcomeOpenRefused },
		"unknown outcome":      func(e *AuthEvent) { e.Outcome = "fine" },
		"address":              func(e *AuthEvent) { e.ClientIP = "not-an-address" },
		"zero count":           func(e *AuthEvent) { e.Count = 0 },
		"huge count":           func(e *AuthEvent) { e.Count = 10_000_001 },
		"future":               func(e *AuthEvent) { e.At = time.Now().Add(time.Hour) },
		"stale":                func(e *AuthEvent) { e.At = time.Now().Add(-48 * time.Hour) },
		"key id":               func(e *AuthEvent) { e.KeyID = "key-1" },
		"fingerprint":          func(e *AuthEvent) { e.Fingerprint = "SHA256:x\n" },
		"user named":           func(e *AuthEvent) { e.UserID = userX },
		"reason":               func(e *AuthEvent) { e.Reason = strings.Repeat("a", 33) },
	}
	for name, spoil := range events {
		r := newRig(t, roomy())
		event := goodEvent()
		spoil(&event)
		if _, err := r.svc.Report(context.Background(), Report{Events: []AuthEvent{event}}); !errors.Is(err, ErrBadReport) {
			t.Errorf("event %s: %v", name, err)
		}
		if len(r.store.eventList()) != 0 {
			t.Errorf("event %s: a malformed batch was partly stored", name)
		}
	}
}

func TestReport_RefusesTooManyEntries(t *testing.T) {
	r := newRig(t, roomy())
	events := make([]AuthEvent, maxReportEntries+1)
	for i := range events {
		events[i] = goodEvent()
	}
	if _, err := r.svc.Report(context.Background(), Report{Events: events}); !errors.Is(err, ErrBadReport) {
		t.Fatalf("%v", err)
	}
}

func TestReport_AnEventWithNoKeyIsAccepted(t *testing.T) {
	r := newRig(t, roomy())
	event := goodEvent()
	event.KeyID, event.Fingerprint, event.Outcome = "", "", OutcomePreAuthRefused
	if _, err := r.svc.Report(context.Background(), Report{Events: []AuthEvent{event}}); err != nil {
		t.Fatal(err)
	}
}
