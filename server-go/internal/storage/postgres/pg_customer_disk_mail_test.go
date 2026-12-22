//go:build integration

package postgres

import (
	"context"
	"testing"
)

const (
	mailTestAlert          = "disk.usage.80-p1-1"
	mailTestOther          = "disk.usage.90-p1-2"
	mailTestRecipient      = "a@example.test"
	mailTestOtherRecipient = "b@example.test"
)

func TestCustomerDiskMailLogSurvivesARestart(t *testing.T) {
	store, _ := setupOrgTest(t)
	ctx := context.Background()
	log := NewCustomerDiskMailLog(store)
	if err := log.MarkSent(ctx, mailTestAlert); err != nil {
		t.Fatal(err)
	}
	if err := log.MarkSent(ctx, mailTestAlert); err != nil {
		t.Fatalf("recording twice: %v", err)
	}
	// A second log over the same database is a restarted process.
	sent, err := NewCustomerDiskMailLog(store).Sent(ctx, []string{mailTestAlert, mailTestOther})
	if err != nil || !sent[mailTestAlert] || sent[mailTestOther] {
		t.Fatalf("sent = %v, %v", sent, err)
	}
	if got, err := log.Sent(ctx, nil); err != nil || len(got) != 0 {
		t.Fatalf("no ids: %v %v", got, err)
	}
}

// EXC-1067 item 4: recording a mail does not prune; only Prune does, and it drops what is old.
func TestMarkSent_DoesNotPruneOnEveryCall(t *testing.T) {
	store, _ := setupOrgTest(t)
	ctx := context.Background()
	log := NewCustomerDiskMailLog(store)
	if err := log.MarkSent(ctx, mailTestAlert); err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.Exec(`UPDATE customer_disk_mail_log SET sent_at = now() - interval '91 days'`); err != nil {
		t.Fatal(err)
	}
	if err := log.MarkSent(ctx, mailTestOther); err != nil {
		t.Fatal(err)
	}
	sent, _ := log.Sent(ctx, []string{mailTestAlert, mailTestOther})
	if !sent[mailTestAlert] || !sent[mailTestOther] {
		t.Fatalf("MarkSent pruned: %v", sent)
	}
	if err := log.Prune(ctx); err != nil {
		t.Fatal(err)
	}
	sent, _ = log.Sent(ctx, []string{mailTestAlert, mailTestOther})
	if sent[mailTestAlert] || !sent[mailTestOther] {
		t.Fatalf("after Prune: %v", sent)
	}
}

func TestCustomerDiskMailLogSentAtIsIndexed(t *testing.T) {
	store, _ := setupOrgTest(t)
	var found string
	err := store.db.QueryRow(`SELECT indexname FROM pg_indexes WHERE tablename = 'customer_disk_mail_log' AND indexdef LIKE '%(sent_at)%'`).Scan(&found)
	if err != nil {
		t.Fatalf("no index on sent_at: %v", err)
	}
}

// A claim is taken once, by the first caller, and is free again after Release.
func TestCustomerDiskMailLogClaimIsTakenOnceAndReleasable(t *testing.T) {
	store, _ := setupOrgTest(t)
	ctx := context.Background()
	first, second := NewCustomerDiskMailLog(store), NewCustomerDiskMailLog(store)
	if won, err := first.Claim(ctx, mailTestAlert, mailTestRecipient); err != nil || !won {
		t.Fatalf("first claim: %v %v", won, err)
	}
	if won, err := second.Claim(ctx, mailTestAlert, mailTestRecipient); err != nil || won {
		t.Fatalf("second claim of the same mail won: %v %v", won, err)
	}
	if won, err := second.Claim(ctx, mailTestAlert, mailTestOtherRecipient); err != nil || !won {
		t.Fatalf("another recipient's claim: %v %v", won, err)
	}
	if sent, _ := first.Sent(ctx, []string{mailTestAlert}); sent[mailTestAlert] {
		t.Fatal("a claim must not read as the notice being done")
	}
	if err := first.Release(ctx, mailTestAlert, mailTestRecipient); err != nil {
		t.Fatal(err)
	}
	if won, err := second.Claim(ctx, mailTestAlert, mailTestRecipient); err != nil || !won {
		t.Fatalf("claim after release: %v %v", won, err)
	}
}
