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

// A restore refuses a key's tokens to a later time without moving the time of the revoke, which is what the next
// restore compares a key's age with.
func TestStampingARevokedKeyKeepsTheTimeOfTheRevoke(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	at := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	later := time.Now().UTC().Truncate(time.Second)
	const project = "proj-stamp"
	listed := domain.RevokedAPIKey{ProjectID: project, KeyID: 1, RevokedAt: at}
	if _, err := s.RecordRevokedAPIKey(ctx, listed); err != nil {
		t.Fatal(err)
	}
	// One already on the list, and one only the audit log knew.
	unlisted := domain.RevokedAPIKey{ProjectID: project, KeyID: 2, RevokedAt: at}
	for _, row := range []domain.RevokedAPIKey{listed, unlisted} {
		for _, to := range []time.Time{later, later.Add(-time.Hour)} {
			if err := s.StampRevokedAPIKey(ctx, row, to); err != nil {
				t.Fatal(err)
			}
		}
	}
	record, _, err := s.APIKeyRevocations(ctx, project)
	if err != nil || len(record) != 2 || record[0] != listed || record[1] != unlisted {
		t.Fatalf("the record moved: %+v %v", record, err)
	}
	refusing := revokedRowsOf(t, s, project, later.Add(-time.Minute))
	if len(refusing) != 2 || !refusing[0].RevokedAt.Equal(later) || !refusing[1].RevokedAt.Equal(later) {
		t.Fatalf("the list: %+v", refusing)
	}
	if err := s.StampRevokedAPIKey(ctx, domain.RevokedAPIKey{ProjectID: project}, later); err == nil {
		t.Fatal("a row without a key was written")
	}
}

// The release before keeps sweeping old rows while it runs beside this one, or after a way back to it. A revoke
// made through Studio is still on record in the audit log.
func TestASweptRevokeIsStillOnRecordInTheAuditLog(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	at := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	const project = "proj-swept"
	row := domain.RevokedAPIKey{ProjectID: project, KeyID: 5, RevokedAt: at}
	if _, err := s.RecordRevokedAPIKey(ctx, row); err != nil {
		t.Fatal(err)
	}
	if err := s.LogAudit(ctx, &domain.AuditEntry{Action: "sdk_key.revoke", Resource: "sdk_key", ResourceID: project, Details: `{"keyId":5}`, Timestamp: &at}); err != nil {
		t.Fatal(err)
	}
	// The statement the release before runs.
	if _, err := s.DB().ExecContext(ctx, `DELETE FROM revoked_api_keys WHERE revoked_at < $1`, at.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	record, highest, err := s.APIKeyRevocations(ctx, project)
	if err != nil || len(record) != 1 || record[0] != row || highest != 5 {
		t.Fatalf("after the sweep: %+v %d %v", record, highest, err)
	}
}
