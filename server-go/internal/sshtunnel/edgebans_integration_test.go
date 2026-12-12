//go:build integration

package sshtunnel

import (
	"context"
	"database/sql"
	"net/netip"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/testutil/pgstore"
)

var (
	edgeV4 = netip.MustParsePrefix("203.0.113.7/32")
	edgeV6 = netip.MustParsePrefix("2001:db8:1:2::/64")
)

func TestPostgresEdgeStore_FailuresAreSummedOverTheWindowOnly(t *testing.T) {
	store := NewPostgresEdgeStore(pgstore.New(t).DB())
	ctx := context.Background()
	t0 := time.Now().UTC().Truncate(time.Minute)
	window := 5 * time.Minute
	add := func(at time.Time, count int64) int64 {
		t.Helper()
		sums, err := store.AddFailures(ctx, map[netip.Prefix]int64{edgeV4: count}, at, window)
		if err != nil {
			t.Fatal(err)
		}
		return sums[edgeV4]
	}
	if got := add(t0, 5); got != 5 {
		t.Fatalf("first minute sum = %d", got)
	}
	if got := add(t0.Add(time.Minute), 3); got != 8 {
		t.Fatalf("second minute sum = %d, want 8", got)
	}
	if got := add(t0.Add(5*time.Minute), 1); got != 4 {
		t.Fatalf("five minutes on, the first minute is out: sum = %d, want 4", got)
	}
	sums, err := store.AddFailures(ctx, map[netip.Prefix]int64{edgeV6: 2}, t0.Add(5*time.Minute), window)
	if err != nil || sums[edgeV6] != 2 || len(sums) != 1 {
		t.Fatalf("another network: %v, %v", sums, err)
	}
}

// seedEdgeLogin writes a key of the given age at the login and one session
// from clientIP opened ago before now.
func seedEdgeLogin(t *testing.T, db *sql.DB, keyID, userID, clientIP string, keyAge, ago time.Duration) {
	t.Helper()
	opened := time.Now().Add(-ago)
	if _, err := db.Exec(`INSERT INTO ssh_keys (id, user_id, name, algorithm, public_key, fingerprint_sha256, created_at) VALUES ($1, $2, 'laptop', 'ssh-ed25519', 'AAAA', $3, $4)`,
		keyID, userID, "SHA256:"+keyID, opened.Add(-keyAge)); err != nil {
		t.Fatal(err)
	}
	id, err := NewSessionID()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO ssh_tunnel_sessions (id, key_id, key_fingerprint, user_id, project_id, engine, port, client_ip, opened_at) VALUES ($1, $2, 'SHA256:x', $3, 'proj-pppppppppp', 'postgres', 5432, $4, $5)`,
		id, keyID, userID, clientIP, opened); err != nil {
		t.Fatal(err)
	}
}

func TestPostgresEdgeStore_LoginFactsReadQualifyingLoginsAndShares(t *testing.T) {
	db := pgstore.New(t).DB()
	store := NewPostgresEdgeStore(db)
	rules := domain.DefaultSSHEdgeBanRules()
	week := 7 * 24 * time.Hour
	seedEdgeLogin(t, db, "sshk_old", "user-a", "203.0.113.7", week, time.Hour)
	seedEdgeLogin(t, db, "sshk_new", "user-b", "203.0.113.8", week-time.Minute, time.Hour)
	seedEdgeLogin(t, db, "sshk_stale", "user-c", "203.0.113.9", 2*week, 25*time.Hour)
	seedEdgeLogin(t, db, "sshk_v6a", "user-d", "2001:db8:1:2::1", time.Hour, time.Minute)
	seedEdgeLogin(t, db, "sshk_v6b", "user-e", "2001:db8:1:2::2", time.Hour, time.Minute)
	ctx, now := context.Background(), time.Now()
	cases := []struct {
		network    string
		qualifying bool
		logins     int64
		users      int
	}{
		{"203.0.113.7/32", true, 1, 1},
		{"203.0.113.8/32", false, 1, 1},
		{"203.0.113.9/32", false, 0, 0},
		{"2001:db8:1:2::/64", false, 2, 2},
	}
	for _, tc := range cases {
		facts, err := store.LoginFacts(ctx, netip.MustParsePrefix(tc.network), now, rules)
		if err != nil {
			t.Fatal(err)
		}
		if facts.QualifyingLogin != tc.qualifying || facts.NetworkLogins != tc.logins || facts.NetworkUsers != tc.users || facts.TotalLogins != 4 {
			t.Errorf("%s: facts %+v, want qualifying=%v logins=%d users=%d total=4", tc.network, facts, tc.qualifying, tc.logins, tc.users)
		}
	}
}

func banRow(t *testing.T, db *sql.DB, network netip.Prefix) (time.Duration, time.Time) {
	t.Helper()
	var seconds int
	var expires time.Time
	if err := db.QueryRow(`SELECT ban_seconds, expires_at FROM ssh_edge_bans WHERE cidr = $1`, network.String()).Scan(&seconds, &expires); err != nil {
		t.Fatal(err)
	}
	return time.Duration(seconds) * time.Second, expires
}

func TestPostgresEdgeStore_BansDoubleOnARepeatAndSkipAnActiveOne(t *testing.T) {
	db := pgstore.New(t).DB()
	store := NewPostgresEdgeStore(db)
	rules := domain.DefaultSSHEdgeBanRules()
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	placed, err := store.PlaceEdgeBan(ctx, edgeV4, "10 failed logins in 5m0s", now, rules)
	if err != nil || !placed {
		t.Fatalf("first ban: %v, %v", placed, err)
	}
	if length, expires := banRow(t, db, edgeV4); length != 15*time.Minute || !expires.Equal(now.Add(15*time.Minute)) {
		t.Fatalf("first ban %s until %s", length, expires)
	}
	placed, err = store.PlaceEdgeBan(ctx, edgeV4, "again", now.Add(time.Minute), rules)
	if err != nil || placed {
		t.Fatalf("an active ban was placed again: %v, %v", placed, err)
	}
	later := now.Add(time.Hour)
	if placed, err = store.PlaceEdgeBan(ctx, edgeV4, "again", later, rules); err != nil || !placed {
		t.Fatalf("repeat: %v, %v", placed, err)
	}
	if length, expires := banRow(t, db, edgeV4); length != 30*time.Minute || !expires.Equal(later.Add(30*time.Minute)) {
		t.Fatalf("repeat ban %s until %s, want 30m", length, expires)
	}
	muchLater := later.Add(rules.Keep + time.Hour)
	if placed, err = store.PlaceEdgeBan(ctx, edgeV4, "fresh", muchLater, rules); err != nil || !placed {
		t.Fatalf("after the keep window: %v, %v", placed, err)
	}
	if length, _ := banRow(t, db, edgeV4); length != 15*time.Minute {
		t.Fatalf("a ban after 14 clean days is %s, want 15m", length)
	}
}

func TestPostgresEdgeStore_TheDenyListServesChangesAndSnapshots(t *testing.T) {
	db := pgstore.New(t).DB()
	store := NewPostgresEdgeStore(db)
	rules := domain.DefaultSSHEdgeBanRules()
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	if _, err := store.PlaceEdgeBan(ctx, edgeV4, "n", now, rules); err != nil {
		t.Fatal(err)
	}
	if _, err := store.PlaceEdgeBan(ctx, edgeV6, "n", now.Add(-time.Hour), rules); err != nil {
		t.Fatal(err)
	}
	snapshot, err := store.DenyAfter(ctx, "")
	if err != nil || !snapshot.Snapshot || len(snapshot.Entries) != 1 || snapshot.Entries[0].CIDR != edgeV4.String() {
		t.Fatalf("snapshot = %+v, %v; an expired ban is left out", snapshot, err)
	}
	delta, err := store.DenyAfter(ctx, snapshot.Cursor)
	if err != nil || delta.Snapshot || len(delta.Entries) != 0 {
		t.Fatalf("nothing changed: %+v, %v", delta, err)
	}
	other := netip.MustParsePrefix("203.0.113.99/32")
	if _, err := store.PlaceEdgeBan(ctx, other, "n", now, rules); err != nil {
		t.Fatal(err)
	}
	delta, err = store.DenyAfter(ctx, snapshot.Cursor)
	if err != nil || delta.Snapshot || len(delta.Entries) != 1 || delta.Entries[0].CIDR != other.String() ||
		!delta.Entries[0].ExpiresAt.Equal(now.Add(15*time.Minute)) {
		t.Fatalf("delta = %+v, %v", delta, err)
	}
	if again, err := store.DenyAfter(ctx, "not-a-cursor"); err != nil || !again.Snapshot {
		t.Fatalf("a cursor that is not ours gets a snapshot: %+v, %v", again, err)
	}
}

func TestPostgresStore_PurgeDropsOldEdgeBansAndFailures(t *testing.T) {
	db := pgstore.New(t).DB()
	edge, store := NewPostgresEdgeStore(db), NewPostgresStore(db)
	rules := domain.DefaultSSHEdgeBanRules()
	ctx := context.Background()
	now := time.Now().UTC()
	old := now.Add(-rules.Keep - time.Hour)
	if _, err := edge.PlaceEdgeBan(ctx, edgeV4, "n", old, rules); err != nil {
		t.Fatal(err)
	}
	if _, err := edge.PlaceEdgeBan(ctx, edgeV6, "n", now, rules); err != nil {
		t.Fatal(err)
	}
	if _, err := edge.AddFailures(ctx, map[netip.Prefix]int64{edgeV4: 3}, now.Add(-2*time.Hour), rules.Window); err != nil {
		t.Fatal(err)
	}
	if _, err := edge.AddFailures(ctx, map[netip.Prefix]int64{edgeV6: 3}, now, rules.Window); err != nil {
		t.Fatal(err)
	}
	purged, err := store.Purge(ctx, now, DefaultRetention())
	if err != nil || purged.EdgeBans != 1 || purged.EdgeFailures != 1 {
		t.Fatalf("purged %+v, %v", purged, err)
	}
	var bans, failures int
	if err := db.QueryRow(`SELECT (SELECT count(*) FROM ssh_edge_bans), (SELECT count(*) FROM ssh_edge_failures)`).Scan(&bans, &failures); err != nil || bans != 1 || failures != 1 {
		t.Fatalf("left %d bans, %d failure rows, %v", bans, failures, err)
	}
}
