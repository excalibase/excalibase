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
		if err := s.RecordRevokedAPIKey(ctx, row); err != nil {
			t.Fatal(err)
		}
	}
	// A second revoke never moves a row back in time.
	earlier := recent
	earlier.RevokedAt = at.Add(-time.Hour)
	if err := s.RecordRevokedAPIKey(ctx, earlier); err != nil {
		t.Fatal(err)
	}
	mine := func() (found []domain.RevokedAPIKey) {
		rows, err := s.RevokedAPIKeys(ctx, at.Add(-2*time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		for _, row := range rows {
			if row.ProjectID == "proj-revoked" {
				found = append(found, row)
			}
		}
		return found
	}
	if got := mine(); len(got) != 1 || got[0] != recent {
		t.Fatalf("listed %+v", got)
	}
	if err := s.SweepRevokedAPIKeys(ctx, at.Add(-2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	all, err := s.RevokedAPIKeys(ctx, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range all {
		if row.ProjectID == "proj-revoked" && row.KeyID == 1 {
			t.Fatal("an old row survived the sweep")
		}
	}
	if err := s.RecordRevokedAPIKey(ctx, domain.RevokedAPIKey{ProjectID: "p"}); err == nil {
		t.Fatal("a row without a key was written")
	}
}
