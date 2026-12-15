//go:build integration

package sshkeys_test

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/credgen"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/sshkeys"
	"github.com/excalibase/provisioning-poc/internal/testutil/pgstore"
)

func setRevokedAt(t *testing.T, db *sql.DB, id string, at time.Time) {
	t.Helper()
	if _, err := db.Exec(`UPDATE ssh_keys SET revoked_at = $2 WHERE id = $1`, id, at); err != nil {
		t.Fatal(err)
	}
}

func keyRowExists(t *testing.T, db *sql.DB, id string) bool {
	t.Helper()
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM ssh_keys WHERE id = $1`, id).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n == 1
}

// A deleted account's tombstones stay until the bastion has had every chance to pull the revoke, then go,
// so an account purge removes the personal data (name, public key, last IP) too. Nothing else is touched.
func TestStore_PurgesOldTombstonesOfDeletedUsersOnly(t *testing.T) {
	platform := pgstore.New(t)
	ctx := credgen.Unchecked(context.Background())
	db := platform.DB()
	store := sshkeys.NewPostgresStore(db, domain.DefaultSSHKeyLimits())
	seedUser(t, platform, "purge-gone")
	seedUser(t, platform, "purge-live")
	add := func(user string, n int) *sshkeys.Key {
		key := newKey(t, user, fingerprint(n))
		if err := store.Create(ctx, key, baseTime); err != nil {
			t.Fatal(err)
		}
		return key
	}
	goneOld, goneRecent, goneActive := add("purge-gone", 1), add("purge-gone", 2), add("purge-gone", 3)
	liveRevokedOld, liveActive := add("purge-live", 4), add("purge-live", 5)

	// A revoke of the live user's own key long ago: audit, not a tombstone of a deleted account.
	if _, err := store.Revoke(ctx, "purge-live", liveRevokedOld.ID, baseTime); err != nil {
		t.Fatal(err)
	}
	// The gone user's keys are revoked first, then aged by hand: two old, one recent.
	if err := platform.DeleteUser(ctx, "purge-gone"); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	setRevokedAt(t, db, goneOld.ID, now.Add(-100*time.Hour))
	setRevokedAt(t, db, goneRecent.ID, now.Add(-time.Hour))
	// An unrevoked key of a deleted user is the revoke sweep's to handle, not the purge's.
	if _, err := db.Exec(`UPDATE ssh_keys SET revoked_at = NULL WHERE id = $1`, goneActive.ID); err != nil {
		t.Fatal(err)
	}

	purged, err := store.PurgeRevokedOfDeletedUsers(ctx, now.Add(-72*time.Hour))
	if err != nil || purged != 1 {
		t.Fatalf("purged %d, %v; want exactly the old tombstone", purged, err)
	}
	for name, tc := range map[string]struct {
		id   string
		want bool
	}{
		"old tombstone of a deleted user":      {goneOld.ID, false},
		"recent tombstone, still being pulled": {goneRecent.ID, true},
		"unrevoked key of a deleted user":      {goneActive.ID, true},
		"old revoke of a live user's key":      {liveRevokedOld.ID, true},
		"active key of a live user":            {liveActive.ID, true},
	} {
		if got := keyRowExists(t, db, tc.id); got != tc.want {
			t.Errorf("%s: row exists = %v, want %v", name, got, tc.want)
		}
	}
	if again, err := store.PurgeRevokedOfDeletedUsers(ctx, now.Add(-72*time.Hour)); err != nil || again != 0 {
		t.Fatalf("a second purge removed %d, %v", again, err)
	}
}
