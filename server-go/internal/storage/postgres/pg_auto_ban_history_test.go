//go:build integration

package postgres

import (
	"context"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

func autoBanRow(t *testing.T, store *Store, project, action, details string, at time.Time) {
	t.Helper()
	logAudit(t, store, domain.AuditEntry{UserID: domain.DBBanAutoActor, Action: action, Resource: "db_endpoint", ResourceID: project, ProjectID: project, Details: details, Timestamp: &at})
}

func TestAutoBannedSince_FindsOnlyAPlacedBanOfThatAddressAtThatDatabaseInTheWindow(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	now := time.Now().UTC()
	day := now.Add(-24 * time.Hour)
	autoBanRow(t, store, "p1", domain.AuditActionDBBanAuto, `{"cidr":"203.0.113.9/32","outcome":"saved"}`, now.Add(-2*time.Hour))
	autoBanRow(t, store, "p1", domain.AuditActionDBBanAuto, `{"cidr":"203.0.113.77/32","outcome":"saved"}`, now.Add(-2*time.Hour))
	autoBanRow(t, store, "p1", domain.AuditActionDBBanAuto, `{"cidr":"2001:db8::9/128","outcome":"saved"}`, now.Add(-time.Hour))
	autoBanRow(t, store, "p1", domain.AuditActionDBBanAuto, `{"cidr":"203.0.113.5/32","outcome":"saved"}`, now.Add(-30*time.Hour))
	autoBanRow(t, store, "p1", domain.AuditActionDBBanAuto+".dry_run", `{"cidr":"203.0.113.6/32"}`, now.Add(-time.Hour))
	autoBanRow(t, store, "p2", domain.AuditActionDBBanAuto, `{"cidr":"203.0.113.8/32","outcome":"saved"}`, now.Add(-time.Hour))
	for name, tc := range map[string]struct {
		project, cidr string
		want          bool
	}{
		"banned two hours ago":                   {"p1", "203.0.113.9/32", true},
		"an IPv6 address":                        {"p1", "2001:db8::9/128", true},
		"a longer address that starts the same":  {"p1", "203.0.113.7/32", false},
		"a shorter address that ends the same":   {"p1", "03.0.113.9/32", false},
		"banned over a day ago":                  {"p1", "203.0.113.5/32", false},
		"only a dry run":                         {"p1", "203.0.113.6/32", false},
		"banned at another database":             {"p1", "203.0.113.8/32", false},
		"the same address at the other database": {"p2", "203.0.113.8/32", true},
		"never banned":                           {"p1", "198.51.100.1/32", false},
	} {
		got, err := store.AutoBannedSince(ctx, tc.project, tc.cidr, day)
		if err != nil || got != tc.want {
			t.Errorf("%s: got %v, %v; want %v", name, got, err, tc.want)
		}
	}
}
