package service

import (
	"context"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/nats-io/nats.go"
)

var _ ConfirmedPublisher = (*PolicyChangePublisher)(nil)

func TestPublishConfirmed_WithoutABusThereIsNothingToTell(t *testing.T) {
	publisher, err := NewPolicyChangePublisher("")
	if err != nil {
		t.Fatalf("construct: %v", err)
	}
	if err := publisher.PublishConfirmed(context.Background(), domain.PolicyChangeEvent{ProjectID: "p"}); err != nil {
		t.Fatalf("a deployment with no bus must not fail a suspension: %v", err)
	}
}

func TestPublishConfirmed_ABusThatIsDownIsAnError(t *testing.T) {
	publisher, err := NewPolicyChangePublisher("nats://127.0.0.1:1", nats.RetryOnFailedConnect(true))
	if err != nil {
		t.Fatalf("construct: %v", err)
	}
	t.Cleanup(publisher.Close)
	if err := publisher.PublishConfirmed(context.Background(), domain.PolicyChangeEvent{ProjectID: "p"}); err == nil {
		t.Fatal("an event the bus never saw was reported as sent")
	}
}

func TestSigningKeysChanged_WithoutABusThereIsNothingToTell(t *testing.T) {
	publisher, _ := NewPolicyChangePublisher("")
	if err := publisher.PublishSigningKeysChanged(context.Background()); err != nil {
		t.Fatalf("no bus must not fail a rotation: %v", err)
	}
}

func TestSigningKeysChanged_ABusThatIsDownIsAnError(t *testing.T) {
	publisher, err := NewPolicyChangePublisher("nats://127.0.0.1:1", nats.RetryOnFailedConnect(true))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(publisher.Close)
	if err := publisher.PublishSigningKeysChanged(context.Background()); err == nil {
		t.Fatal("a signal the bus never saw was reported as sent")
	}
}

func TestSigningKeysSubjectIsOutsideThePolicySubjectsAProjectCouldSpell(t *testing.T) {
	if SigningKeysChangedSubject != "signing-keys.changed" {
		t.Fatalf("subject = %q: auth subscribes to exactly this", SigningKeysChangedSubject)
	}
}
