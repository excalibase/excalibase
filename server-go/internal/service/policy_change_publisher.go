// Package service — NATS publisher for RLS / CLS policy changes.
//
// Excalibase-graphql subscribes to "policies.{projectId}.changed" to
// invalidate its in-process PolicyCache when an operator modifies
// policies via the provisioning REST endpoints. The publisher is
// nil-tolerant, lazy and never blocks the caller on NATS errors.
package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/metrics"
	"github.com/nats-io/nats.go"
)

// policyPublisherName labels this publisher's bus metrics.
const policyPublisherName = "policy-change-publisher"

// PolicyChangePublisher publishes RLS / CLS policy mutation events to NATS.
type PolicyChangePublisher struct {
	nc *nats.Conn
}

// NewPolicyChangePublisher dials NATS. A blank natsURL yields a no-op
// publisher — useful for local dev / unit tests. opts carries the
// svc-provisioning credential, inbox prefix and the shared resilience
// options (see natsauth.ClientOptions).
//
// With those options the dial does not block on a bus that is down: the
// publisher is constructed, reports NotConnected, and starts delivering once
// the bus is back.
func NewPolicyChangePublisher(natsURL string, opts ...nats.Option) (*PolicyChangePublisher, error) {
	if natsURL == "" {
		return &PolicyChangePublisher{}, nil
	}
	nc, err := nats.Connect(natsURL, opts...)
	if err != nil {
		return nil, fmt.Errorf("nats connect: %w", err)
	}
	return &PolicyChangePublisher{nc: nc}, nil
}

// Connected reports whether events published right now would reach the bus.
func (p *PolicyChangePublisher) Connected() bool {
	return p != nil && p.nc != nil && p.nc.IsConnected()
}

// PublishPolicyChange satisfies handler.PolicyChangePublisher. The interface
// returns nothing — the policy write has already committed — so a dropped
// event is surfaced on excalibase_nats_publish_dropped_total rather than
// disappearing into a log line nobody alerts on.
func (p *PolicyChangePublisher) PublishPolicyChange(_ context.Context, evt domain.PolicyChangeEvent) {
	if p == nil || p.nc == nil {
		return
	}
	payload, err := json.Marshal(evt)
	if err != nil {
		log.Printf("WARN: policy change marshal: %v", err)
		return
	}
	subject := fmt.Sprintf("policies.%s.changed", evt.ProjectID)
	if !p.Connected() {
		metrics.CountNatsPublishDropped(policyPublisherName)
		log.Printf("WARN: policy change dropped (%s): nats bus not connected", subject)
		return
	}
	if err := p.nc.Publish(subject, payload); err != nil {
		metrics.CountNatsPublishDropped(policyPublisherName)
		log.Printf("WARN: policy change publish (%s): %v", subject, err)
	}
}

// confirmTimeout bounds how long PublishConfirmed waits for the server to acknowledge.
const confirmTimeout = 3 * time.Second

// PublishConfirmed sends the event and returns once the server has read it, so
// an event the connection buffered during an outage is not taken for delivered.
// For events that must arrive (a suspension), unlike PublishPolicyChange,
// which only counts a drop. A deployment with no bus has nothing to tell and
// returns nil.
func (p *PolicyChangePublisher) PublishConfirmed(ctx context.Context, evt domain.PolicyChangeEvent) error {
	if p == nil || p.nc == nil {
		return nil
	}
	payload, err := json.Marshal(evt)
	if err != nil {
		return fmt.Errorf("marshal policy change: %w", err)
	}
	if !p.Connected() {
		metrics.CountNatsPublishDropped(policyPublisherName)
		return errors.New("nats bus not connected")
	}
	if err := p.nc.Publish(fmt.Sprintf("policies.%s.changed", evt.ProjectID), payload); err != nil {
		metrics.CountNatsPublishDropped(policyPublisherName)
		return fmt.Errorf("publish policy change: %w", err)
	}
	flushCtx, cancel := context.WithTimeout(ctx, confirmTimeout)
	defer cancel()
	if err := p.nc.FlushWithContext(flushCtx); err != nil {
		metrics.CountNatsPublishDropped(policyPublisherName)
		return fmt.Errorf("confirm policy change: %w", err)
	}
	return nil
}

// SigningKeysChangedSubject is what auth listens on to reload its signing keys at once (EXC-17).
const SigningKeysChangedSubject = "signing-keys.changed"

// PublishSigningKeysChanged tells every auth pod to reload its signing keys now and returns once the server
// has read it. The pods also reload on a timer, so a missed signal costs at most that interval.
func (p *PolicyChangePublisher) PublishSigningKeysChanged(ctx context.Context) error {
	if p == nil || p.nc == nil {
		return nil
	}
	if !p.Connected() {
		metrics.CountNatsPublishDropped(policyPublisherName)
		return errors.New("nats bus not connected")
	}
	if err := p.nc.Publish(SigningKeysChangedSubject, []byte(`{"kind":"signing_keys"}`)); err != nil {
		metrics.CountNatsPublishDropped(policyPublisherName)
		return fmt.Errorf("publish signing keys changed: %w", err)
	}
	flushCtx, cancel := context.WithTimeout(ctx, confirmTimeout)
	defer cancel()
	if err := p.nc.FlushWithContext(flushCtx); err != nil {
		metrics.CountNatsPublishDropped(policyPublisherName)
		return fmt.Errorf("confirm signing keys changed: %w", err)
	}
	return nil
}

// Close releases the NATS connection. Safe to call when the connection
// was never established (blank NATS URL path).
func (p *PolicyChangePublisher) Close() {
	if p != nil && p.nc != nil {
		p.nc.Close()
	}
}
