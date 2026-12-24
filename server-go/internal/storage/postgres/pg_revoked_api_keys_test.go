//go:build integration

package postgres

import (
	"context"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

func TestRevokedAPIKeysAreListedUntilSwept(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	at := time.Now().UTC().Truncate(time.Second)
	old := domain.RevokedAPIKey{ProjectID: "proj-revoked", KeyID: 1, RevokedAt: at.Add(-3 * time.Hour)}
	recent := domain.RevokedAPIKey{ProjectID: "proj-revoked", KeyID: 2, RevokedAt: at}
	for _, row := range []domain.RevokedAPIKey{old, recent, recent} {
		if _, err := s.RecordRevokedAPIKey(ctx, row); err != nil {
			t.Fatal(err)
		}
	}
	// A second revoke never moves a row back in time.
	earlier := recent
	earlier.RevokedAt = at.Add(-time.Hour)
	if added, err := s.RecordRevokedAPIKey(ctx, earlier); err != nil || added {
		t.Fatal(err)
	}
	if got := revokedRowsOf(t, s, "proj-revoked", at.Add(-2*time.Hour)); len(got) != 1 || got[0] != recent {
		t.Fatalf("listed %+v", got)
	}
	if err := s.SweepRevokedAPIKeys(ctx, at.Add(-2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if got := revokedRowsOf(t, s, "proj-revoked", time.Time{}); len(got) != 1 {
		t.Fatalf("after the sweep: %+v", got)
	}
	if _, err := s.RecordRevokedAPIKey(ctx, domain.RevokedAPIKey{ProjectID: "p"}); err == nil {
		t.Fatal("a row without a key was written")
	}
}

func TestARevokedKeyRowIsNewOnceAndRemovedOnlyAtItsOwnTime(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	at := time.Date(2026, 12, 24, 10, 0, 0, 123000, time.UTC)
	row := domain.RevokedAPIKey{ProjectID: "proj-removed", KeyID: 7, RevokedAt: at}
	if added, err := s.RecordRevokedAPIKey(ctx, row); err != nil || !added {
		t.Fatalf("first write: %v %v", added, err)
	}
	moved := row
	moved.RevokedAt = at.Add(time.Second)
	if added, err := s.RecordRevokedAPIKey(ctx, moved); err != nil || added {
		t.Fatalf("second write: %v %v", added, err)
	}
	for _, step := range []struct {
		remove domain.RevokedAPIKey
		left   int
	}{{row, 1}, {moved, 0}} {
		if err := s.RemoveRevokedAPIKey(ctx, step.remove); err != nil {
			t.Fatal(err)
		}
		if got := revokedRowsOf(t, s, "proj-removed", at.Add(-time.Hour)); len(got) != step.left {
			t.Fatalf("after removing %v: %+v", step.remove.RevokedAt, got)
		}
	}
}

func revokedRowsOf(t *testing.T, s *Store, projectID string, since time.Time) (found []domain.RevokedAPIKey) {
	t.Helper()
	rows, err := s.RevokedAPIKeys(context.Background(), since)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		if row.ProjectID == projectID {
			found = append(found, row)
		}
	}
	return found
}
