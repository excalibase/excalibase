package handler

import (
	"context"
	"errors"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/ratelimit"
)

func noticeVerifier(counter ratelimit.Counter, sender *recordingSender) *EmailVerifier {
	verifier := NewEmailVerifier(newFakeVerificationStore(), sender, testStudioURL, "")
	verifier.SetRateCounter(counter)
	return verifier
}

// One notice per address per hour holds across replicas.
func TestAccountNoticeIsOnePerAddressAcrossTwoReplicas(t *testing.T) {
	counter := ratelimit.NewMemory()
	sender := &recordingSender{}
	replicas := []*EmailVerifier{noticeVerifier(counter, sender), noticeVerifier(counter, sender)}
	for i := 0; i < 6; i++ {
		if err := replicas[i%2].NotifyAccountExists(context.Background(), "Victim@company.test", false); err != nil {
			t.Fatal(err)
		}
	}
	if len(sender.sent) != 1 {
		t.Fatalf("%d notices from 2 replicas, want 1", len(sender.sent))
	}
}

// A send that failed gives the hour back, on any replica.
func TestAccountNoticeHourIsReleasedWhenTheSendFails(t *testing.T) {
	counter := ratelimit.NewMemory()
	failing := &recordingSender{err: errors.New("provider down")}
	if err := noticeVerifier(counter, failing).NotifyAccountExists(context.Background(), "a@company.test", false); err == nil {
		t.Fatal("a failed send must surface")
	}
	sender := &recordingSender{}
	if err := noticeVerifier(counter, sender).NotifyAccountExists(context.Background(), "a@company.test", false); err != nil {
		t.Fatal(err)
	}
	if len(sender.sent) != 1 {
		t.Fatalf("the failed send kept the hour: %d notices", len(sender.sent))
	}
}

// A budget that cannot be counted sends nothing and says so.
func TestAccountNoticeFailsClosedWhenTheCounterIsDown(t *testing.T) {
	sender := &recordingSender{}
	err := noticeVerifier(unreadableCounter{}, sender).NotifyAccountExists(context.Background(), "a@company.test", false)
	if !errors.Is(err, errCounterUnreadable) || len(sender.sent) != 0 {
		t.Fatalf("err=%v sent=%d", err, len(sender.sent))
	}
}
