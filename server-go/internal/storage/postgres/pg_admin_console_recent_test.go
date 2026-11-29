//go:build integration

package postgres

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/adminconsole"
	"github.com/excalibase/provisioning-poc/internal/domain"
)

func TestRecentSuspensionChangesNamesTheAccountsSuspendedOrUnsuspendedInTheWindow(t *testing.T) {
	store, console := consoleFixture(t)
	ctx := context.Background()
	now := time.Now()
	if err := console.Suspend(ctx, adminconsole.Suspension{UserID: "u-cust", Reason: "proxy", At: now}, nil); err != nil {
		t.Fatalf("Suspend: %v", err)
	}
	// u-other was suspended long ago and unsuspended just now: only the audit trail remembers.
	if err := store.LogAudit(ctx, &domain.AuditEntry{UserID: "u-admin", Action: adminconsole.AuditActionUnsuspend, Resource: "user", ResourceID: "u-other"}); err != nil {
		t.Fatalf("audit: %v", err)
	}
	if err := store.LogAudit(ctx, &domain.AuditEntry{UserID: "u-admin", Action: "user.update", Resource: "user", ResourceID: "u-admin"}); err != nil {
		t.Fatalf("audit: %v", err)
	}

	users, err := console.RecentSuspensionChanges(ctx, now.Add(-time.Hour))
	if err != nil {
		t.Fatalf("RecentSuspensionChanges: %v", err)
	}
	slices.Sort(users)
	if want := []string{"u-cust", "u-other"}; !slices.Equal(users, want) {
		t.Fatalf("recent changes = %v, want %v", users, want)
	}

	later, err := console.RecentSuspensionChanges(ctx, now.Add(time.Hour))
	if err != nil || len(later) != 0 {
		t.Fatalf("nothing changed after the window opened: %v, %v", later, err)
	}
}
