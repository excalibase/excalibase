//go:build integration

package postgres

import (
	"context"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

var banNow = time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)

func banFor(project, cidr string, hours int) domain.DBEndpointBan {
	return domain.DBEndpointBan{ProjectID: project, CIDR: cidr, Reason: domain.DBBanReasonManual, Origin: domain.DBBanOriginAdmin,
		Note: "n", CreatedBy: "u", CreatedAt: banNow, ExpiresAt: banNow.Add(time.Duration(hours) * time.Hour)}
}

func TestDBBansRoundTripAndListOnlyActiveOnesOfTheProject(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	for _, ban := range []domain.DBEndpointBan{banFor("ban-a", "203.0.113.7/32", 2), banFor("ban-a", "198.51.100.0/24", 1), banFor("ban-b", "192.0.2.1/32", 2)} {
		if _, err := store.SaveDBBan(ctx, ban); err != nil {
			t.Fatalf("save %s: %v", ban.CIDR, err)
		}
	}
	got, err := store.ListDBBans(ctx, "ban-a", banNow.Add(30*time.Minute))
	if err != nil || len(got) != 2 {
		t.Fatalf("got %+v, %v", got, err)
	}
	later, err := store.ListDBBans(ctx, "ban-a", banNow.Add(90*time.Minute))
	if err != nil || len(later) != 1 || later[0].CIDR != "203.0.113.7/32" {
		t.Fatalf("an expired ban is listed: %+v, %v", later, err)
	}
	if got[0].Note != "n" || got[0].Origin != domain.DBBanOriginAdmin || got[0].Reason != domain.DBBanReasonManual {
		t.Fatalf("columns lost: %+v", got[0])
	}
}

func TestDBBanSaveReplacesTheSameAddressAndKeepsItsHits(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	if _, err := store.SaveDBBan(ctx, banFor("ban-c", "203.0.113.7/32", 2)); err != nil {
		t.Fatalf("save: %v", err)
	}
	mustExec(t, store, `UPDATE database_endpoint_bans SET hits = 7 WHERE project_id = 'ban-c'`)
	extended, err := store.SaveDBBan(ctx, banFor("ban-c", "203.0.113.7/32", 48))
	if err != nil || extended.Hits != 7 || !extended.ExpiresAt.Equal(banNow.Add(48*time.Hour)) {
		t.Fatalf("got %+v, %v", extended, err)
	}
	got, _ := store.ListDBBans(ctx, "ban-c", banNow)
	if len(got) != 1 {
		t.Fatalf("one ban per address, got %+v", got)
	}
}

func TestDBBanTableRefusesWhatTheDomainWouldNot(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	noExpiry := banFor("ban-d", "203.0.113.7/32", 2)
	noExpiry.ExpiresAt = noExpiry.CreatedAt
	badReason := banFor("ban-d", "203.0.113.8/32", 2)
	badReason.Reason = "because"
	for name, ban := range map[string]domain.DBEndpointBan{"no time to live": noExpiry, "unknown reason": badReason} {
		if _, err := store.SaveDBBan(ctx, ban); err == nil {
			t.Errorf("%s: stored", name)
		}
	}
}

func TestDBBanDeleteLiftsOneAndReportsWhetherThereWasOne(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	if _, err := store.SaveDBBan(ctx, banFor("ban-e", "203.0.113.7/32", 2)); err != nil {
		t.Fatalf("save: %v", err)
	}
	if lifted, err := store.DeleteDBBan(ctx, "ban-e", "203.0.113.7/32"); err != nil || !lifted {
		t.Fatalf("lift: %v, %v", lifted, err)
	}
	if lifted, err := store.DeleteDBBan(ctx, "ban-e", "203.0.113.7/32"); err != nil || lifted {
		t.Fatalf("second lift: %v, %v", lifted, err)
	}
}

func TestDBBanSweepFindsAndDropsOnlyLapsedBans(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	for _, ban := range []domain.DBEndpointBan{banFor("ban-f", "203.0.113.7/32", 1), banFor("ban-f", "203.0.113.8/32", 5), banFor("ban-g", "203.0.113.9/32", 5)} {
		if _, err := store.SaveDBBan(ctx, ban); err != nil {
			t.Fatalf("save: %v", err)
		}
	}
	at := banNow.Add(2 * time.Hour)
	projects, err := store.ProjectsWithExpiredDBBans(ctx, at)
	if err != nil || len(projects) != 1 || projects[0] != "ban-f" {
		t.Fatalf("got %v, %v", projects, err)
	}
	if dropped, err := store.DeleteExpiredDBBans(ctx, "ban-f", at); err != nil || dropped != 1 {
		t.Fatalf("dropped %d, %v", dropped, err)
	}
	if left, _ := store.ListDBBans(ctx, "ban-f", at); len(left) != 1 {
		t.Fatalf("the live ban went with it: %+v", left)
	}
}

func TestDBBanDeleteAllForgetsTheProjectOnly(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	for _, ban := range []domain.DBEndpointBan{banFor("ban-h", "203.0.113.7/32", 2), banFor("ban-i", "203.0.113.7/32", 2)} {
		if _, err := store.SaveDBBan(ctx, ban); err != nil {
			t.Fatalf("save: %v", err)
		}
	}
	for range 2 {
		if err := store.DeleteDBBans(ctx, "ban-h"); err != nil {
			t.Fatalf("delete: %v", err)
		}
	}
	if gone, _ := store.ListDBBans(ctx, "ban-h", banNow); len(gone) != 0 {
		t.Fatalf("still there: %+v", gone)
	}
	if kept, _ := store.ListDBBans(ctx, "ban-i", banNow); len(kept) != 1 {
		t.Fatalf("another project lost its ban: %+v", kept)
	}
}
