//go:build integration

package service

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/natsauth"
	"github.com/nats-io/nats.go"
)

// TestSuspensionAnnouncer_DeliversOnceTheBusIsUp is the EXC-845 reliability
// pin: a suspension made while NATS is unreachable is reported, then reaches
// the engine's subject as soon as the bus returns, with no second suspend.
func TestSuspensionAnnouncer_DeliversOnceTheBusIsUp(t *testing.T) {
	port := reserveHostPort(t)
	url := fmt.Sprintf("nats://127.0.0.1:%d", port)
	opts, err := natsauth.ClientOptions(natsauth.PrincipalProvisioning, "", "CDC")
	if err != nil {
		t.Fatalf("ClientOptions: %v", err)
	}
	publisher, err := NewPolicyChangePublisher(url, opts...)
	if err != nil {
		t.Fatalf("publisher: %v", err)
	}
	t.Cleanup(publisher.Close)
	announcer := NewSuspensionAnnouncer(publisher, slicesRepeat(time.Second, 40))
	t.Cleanup(announcer.Close)

	if err := announcer.AnnounceSuspensionChange(context.Background(), "proj-suspended"); err == nil {
		t.Fatal("an announcement while the bus is down must be reported")
	}

	startNATSOnHostPort(t, port)
	// Listening before the publisher has found its bus again, so the retry is
	// the only thing that can put the event in front of this subscriber.
	events := subscribeToSuspensions(t, url)
	waitForBus(t, publisher.Connected)
	select {
	case evt := <-events:
		if evt.ProjectID != "proj-suspended" || evt.Kind != domain.SuspensionChangeKind {
			t.Fatalf("event = %+v", evt)
		}
	case <-time.After(45 * time.Second):
		t.Fatal("the suspension never reached the bus")
	}
}

func slicesRepeat(delay time.Duration, times int) []time.Duration {
	delays := make([]time.Duration, times)
	for i := range delays {
		delays[i] = delay
	}
	return delays
}

func subscribeToSuspensions(t *testing.T, url string) <-chan domain.PolicyChangeEvent {
	t.Helper()
	conn, err := nats.Connect(url)
	if err != nil {
		t.Fatalf("subscriber connect: %v", err)
	}
	t.Cleanup(conn.Close)
	events := make(chan domain.PolicyChangeEvent, 8)
	if _, err := conn.Subscribe("policies.*.changed", func(msg *nats.Msg) {
		var evt domain.PolicyChangeEvent
		if json.Unmarshal(msg.Data, &evt) == nil {
			events <- evt
		}
	}); err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	if err := conn.Flush(); err != nil {
		t.Fatalf("flush: %v", err)
	}
	return events
}
