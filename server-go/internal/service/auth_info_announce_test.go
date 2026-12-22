package service

import (
	"context"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/nats-io/nats.go"
	"github.com/prometheus/client_golang/prometheus"
)

// EXC-1112: one announcement per change, on the event auth and the engine read.

func announcedAuthChange(projectID string) domain.PolicyChangeEvent {
	return domain.PolicyChangeEvent{ProjectID: projectID, Kind: "project", Resource: "auth", Op: domain.OpChangeUpdate}
}

func announceRecorded(ctx context.Context, projectID string) []domain.PolicyChangeEvent {
	events := &fakePolicyPublisher{}
	svc := &ProvisioningService{}
	svc.SetProjectEventPublisher(events)
	svc.AnnounceAuthInfoChanged(ctx, projectID)
	return events.events
}

func TestAnnounceAuthInfoChangedSendsOneProjectChange(t *testing.T) {
	events := announceRecorded(context.Background(), "proj-a")
	if len(events) != 1 || events[0] != announcedAuthChange("proj-a") {
		t.Fatalf("events = %+v, want exactly %+v", events, announcedAuthChange("proj-a"))
	}
}

// The setting is already saved: a caller that has gone away must not lose the announcement.
func TestAnnounceAuthInfoChangedSendsAfterTheRequestIsCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	events := announceRecorded(ctx, "proj-a")
	if len(events) != 1 || events[0] != announcedAuthChange("proj-a") {
		t.Fatalf("events = %+v, want exactly %+v", events, announcedAuthChange("proj-a"))
	}
}

// Without a bus, and without a service, a settings save carries on.
func TestAnnounceAuthInfoChangedWithoutAPublisherDoesNothing(t *testing.T) {
	for name, svc := range map[string]*ProvisioningService{"no service": nil, "no publisher": {}} {
		t.Run(name, func(t *testing.T) {
			defer func() {
				if r := recover(); r != nil {
					t.Fatalf("panic: %v", r)
				}
			}()
			svc.AnnounceAuthInfoChanged(context.Background(), "proj-a")
		})
	}
}

// A bus that is down costs one counted drop, never a failed or stuck save.
func TestAnnounceAuthInfoChangedCountsADropWhenTheBusIsDown(t *testing.T) {
	publisher, err := NewPolicyChangePublisher("nats://127.0.0.1:1", nats.RetryOnFailedConnect(true))
	if err != nil {
		t.Fatalf("publisher: %v", err)
	}
	t.Cleanup(publisher.Close)
	svc := &ProvisioningService{}
	svc.SetProjectEventPublisher(publisher)
	before := droppedPolicyChanges(t)

	svc.AnnounceAuthInfoChanged(context.Background(), "proj-a")

	if got := droppedPolicyChanges(t) - before; got != 1 {
		t.Fatalf("dropped = %v, want 1", got)
	}
}

func droppedPolicyChanges(t *testing.T) float64 {
	t.Helper()
	families, err := prometheus.DefaultGatherer.Gather()
	if err != nil {
		t.Fatalf("gather: %v", err)
	}
	for _, family := range families {
		if family.GetName() != "excalibase_nats_publish_dropped_total" {
			continue
		}
		for _, metric := range family.GetMetric() {
			for _, label := range metric.GetLabel() {
				if label.GetValue() == policyPublisherName {
					return metric.GetCounter().GetValue()
				}
			}
		}
	}
	return 0
}
