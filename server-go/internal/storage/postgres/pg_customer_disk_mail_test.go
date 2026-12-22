//go:build integration

package postgres

import (
	"context"
	"testing"
)

func TestCustomerDiskMailLogSurvivesARestartAndPrunesOldRows(t *testing.T) {
	store, _ := setupOrgTest(t)
	ctx := context.Background()
	log := NewCustomerDiskMailLog(store)
	if err := log.MarkSent(ctx, "disk.usage.80-p1-1"); err != nil {
		t.Fatal(err)
	}
	if err := log.MarkSent(ctx, "disk.usage.80-p1-1"); err != nil {
		t.Fatalf("recording twice: %v", err)
	}
	// A second log over the same database is a restarted process.
	sent, err := NewCustomerDiskMailLog(store).Sent(ctx, []string{"disk.usage.80-p1-1", "disk.usage.90-p1-2"})
	if err != nil || !sent["disk.usage.80-p1-1"] || sent["disk.usage.90-p1-2"] {
		t.Fatalf("sent = %v, %v", sent, err)
	}
	if got, err := log.Sent(ctx, nil); err != nil || len(got) != 0 {
		t.Fatalf("no ids: %v %v", got, err)
	}
	if _, err := store.db.Exec(`UPDATE customer_disk_mail_log SET sent_at = now() - interval '91 days'`); err != nil {
		t.Fatal(err)
	}
	if err := log.MarkSent(ctx, "disk.usage.90-p1-2"); err != nil {
		t.Fatal(err)
	}
	sent, _ = log.Sent(ctx, []string{"disk.usage.80-p1-1", "disk.usage.90-p1-2"})
	if sent["disk.usage.80-p1-1"] || !sent["disk.usage.90-p1-2"] {
		t.Fatalf("after pruning: %v", sent)
	}
}
