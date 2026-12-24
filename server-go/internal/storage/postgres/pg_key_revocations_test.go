//go:build integration

package postgres

import (
	"context"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// EXC-1292: what a restore applies is the list together with the audit log, one row per key.
func TestAPIKeyRevocationsGatherTheListAndTheAuditLog(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	at := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	const project, other = "proj-keyrec", "proj-keyrec-other"
	for _, row := range []domain.RevokedAPIKey{
		{ProjectID: project, KeyID: 2, RevokedAt: at},
		{ProjectID: other, KeyID: 40, RevokedAt: at},
	} {
		if _, err := s.RecordRevokedAPIKey(ctx, row); err != nil {
			t.Fatal(err)
		}
	}
	audit := func(resourceID, action, details string, when time.Time) {
		t.Helper()
		if err := s.LogAudit(ctx, &domain.AuditEntry{Action: action, Resource: "sdk_key", ResourceID: resourceID, Details: details, Timestamp: &when}); err != nil {
			t.Fatal(err)
		}
	}
	audit(project, "sdk_key.revoke", `{"keyId":1}`, at.Add(-time.Hour))
	audit(project, "sdk_key.revoke", `{"keyId":2}`, at.Add(time.Minute))
	audit(project, "sdk_key.create", `{"keyId":9,"keyType":"secret"}`, at)
	audit(other, "sdk_key.revoke", `{"keyId":41}`, at)

	rows, highest, err := s.APIKeyRevocations(ctx, project)
	if err != nil {
		t.Fatal(err)
	}
	want := []domain.RevokedAPIKey{
		{ProjectID: project, KeyID: 1, RevokedAt: at.Add(-time.Hour)},
		{ProjectID: project, KeyID: 2, RevokedAt: at.Add(time.Minute)},
	}
	if len(rows) != 2 || rows[0] != want[0] || rows[1] != want[1] || highest != 9 {
		t.Fatalf("rows %+v highest %d", rows, highest)
	}

	audit(project, "sdk_key.revoke", `not json`, at)
	if _, _, err := s.APIKeyRevocations(ctx, project); err == nil {
		t.Fatal("an entry that cannot be read was passed over")
	}
}
