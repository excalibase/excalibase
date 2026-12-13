//go:build integration

package sshtunnel

import (
	"context"
	"database/sql"
	"fmt"
	"net/netip"
	"strings"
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
	if _, err := db.Exec(`INSERT INTO ssh_keys (id, user_id, name, algorithm, public_key, fingerprint_sha256, created_at, last_used_at, last_used_ip) VALUES ($1, $2, 'laptop', 'ssh-ed25519', 'AAAA', $3, $4, $5, $6) ON CONFLICT (id) DO UPDATE SET last_used_at = GREATEST(ssh_keys.last_used_at, EXCLUDED.last_used_at)`,
		keyID, userID, "SHA256:"+keyID, opened.Add(-keyAge), opened, clientIP); err != nil {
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

func TestPostgresEdgeStore_AgedAndActiveUsers(t *testing.T) {
	db := pgstore.New(t).DB()
	store := NewPostgresEdgeStore(db)
	rules := domain.DefaultSSHEdgeBanRules()
	week := 7 * 24 * time.Hour
	seedEdgeLogin(t, db, "sshk_old", "user-a", "203.0.113.7", week, time.Hour)
	seedEdgeLogin(t, db, "sshk_old2", "user-a", "203.0.113.7", 2*week, 2*time.Hour)
	seedEdgeLogin(t, db, "sshk_new", "user-b", "203.0.113.8", week-time.Minute, time.Hour)
	seedEdgeLogin(t, db, "sshk_stale", "user-c", "203.0.113.9", 2*week, 25*time.Hour)
	seedEdgeLogin(t, db, "sshk_v6a", "user-d", "2001:db8:1:2::1", 2*week, time.Minute)
	seedEdgeLogin(t, db, "sshk_v6b", "user-e", "2001:db8:1:2::2", 2*week, time.Minute)
	seedEdgeLogin(t, db, "sshk_v6c", "user-f", "2001:db8:1:3::2", 2*week, time.Minute)
	ctx, now := context.Background(), time.Now()
	cases := map[string]int64{"203.0.113.7/32": 1, "203.0.113.8/32": 0, "203.0.113.9/32": 0, "2001:db8:1:2::/64": 2}
	for network, want := range cases {
		got, err := store.AgedUsers(ctx, netip.MustParsePrefix(network), now, rules)
		if err != nil || got != want {
			t.Errorf("%s: aged users %d, %v; want %d", network, got, err, want)
		}
	}
	active, err := store.ActiveUsers(ctx, now, rules.ExemptWithin)
	if err != nil || active != 5 {
		t.Fatalf("active users %d, %v; want 5 (user-c last logged in 25h ago)", active, err)
	}
}

// The review's attack, against the real queries: three accounts with new keys
// flood sessions from one address and count as no aged user at all.
func TestPostgresEdgeStore_FreshKeysFloodingSessionsCountForNothing(t *testing.T) {
	db := pgstore.New(t).DB()
	store := NewPostgresEdgeStore(db)
	rules := domain.DefaultSSHEdgeBanRules()
	for i, user := range []string{"user-a", "user-b", "user-c"} {
		keyID := fmt.Sprintf("sshk_fresh%d", i)
		for n := range 20 {
			seedEdgeLogin(t, db, keyID, user, "203.0.113.7", time.Hour, time.Duration(n+1)*time.Minute)
		}
	}
	got, err := store.AgedUsers(context.Background(), edgeV4, time.Now(), rules)
	if err != nil || got != 0 {
		t.Fatalf("aged users %d, %v; want 0", got, err)
	}
}

func TestPostgresEdgeStore_BanInForce(t *testing.T) {
	store := NewPostgresEdgeStore(pgstore.New(t).DB())
	rules := domain.DefaultSSHEdgeBanRules()
	ctx, now := context.Background(), time.Now().UTC()
	if banned, err := store.BanInForce(ctx, edgeV4, now); err != nil || banned {
		t.Fatalf("no ban yet: %v, %v", banned, err)
	}
	if _, err := store.PlaceEdgeBan(ctx, edgeV4, "n", now, rules); err != nil {
		t.Fatal(err)
	}
	if banned, err := store.BanInForce(ctx, edgeV4, now.Add(time.Minute)); err != nil || !banned {
		t.Fatalf("a ban in force: %v, %v", banned, err)
	}
	if banned, err := store.BanInForce(ctx, edgeV4, now.Add(rules.FirstBan)); err != nil || banned {
		t.Fatalf("an ended ban: %v, %v", banned, err)
	}
}

// The per-address read is an index range over the address's own sessions,
// not a scan of the day's logins: checked on a day of 20000 sessions from
// 2000 addresses, as the planner sees it after ANALYZE.
func TestPostgresEdgeStore_AgedUsersUsesTheAddressIndex(t *testing.T) {
	db := pgstore.New(t).DB()
	ctx := context.Background()
	if _, err := db.ExecContext(ctx, `INSERT INTO ssh_tunnel_sessions (id, key_id, key_fingerprint, user_id, project_id, engine, port, client_ip, opened_at) SELECT 'sshs_' || lpad(to_hex(n), 32, '0'), 'sshk_' || (n % 500), 'SHA256:x', 'user-' || (n % 500), 'proj-pppppppppp', 'postgres', 5432, '198.18.' || (n % 8) || '.' || (n % 250), now() - (n || ' seconds')::interval FROM generate_series(1, 20000) AS n`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `ANALYZE ssh_tunnel_sessions`); err != nil {
		t.Fatal(err)
	}
	rules := domain.DefaultSSHEdgeBanRules()
	for _, network := range []string{"198.18.3.7/32", edgeV6.String()} {
		plan := explain(t, db, agedUsersSQL, network, time.Now(), interval(rules.ExemptWithin), interval(rules.ExemptKeyAge), edgeFactsScanLimit)
		if !strings.Contains(plan, "idx_ssh_tunnel_sessions_client_opened") {
			t.Fatalf("the aged-users read of %s does not use the address index:\n%s", network, plan)
		}
		if testing.Verbose() {
			t.Logf("plan for %s:\n%s", network, plan)
		}
	}
}

func explain(t *testing.T, db *sql.DB, query string, args ...any) string {
	t.Helper()
	rows, err := db.Query("EXPLAIN "+query, args...)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var plan strings.Builder
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			t.Fatal(err)
		}
		plan.WriteString(line + "\n")
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return plan.String()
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

func TestPostgresStore_KeySuspensionsHoldAcrossReplicasAndArePurged(t *testing.T) {
	db := pgstore.New(t).DB()
	replicaA, replicaB := NewPostgresStore(db), NewPostgresStore(db)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	if err := replicaA.SuspendKeys(ctx, map[string]time.Time{"sshk_a": now.Add(15 * time.Minute), "sshk_b": now.Add(5 * time.Minute)}); err != nil {
		t.Fatal(err)
	}
	if err := replicaA.SuspendKeys(ctx, map[string]time.Time{"sshk_a": now.Add(time.Minute)}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		key  string
		at   time.Time
		want bool
	}{
		{"sshk_a", now.Add(10 * time.Minute), true},
		{"sshk_b", now, true},
		{"sshk_b", now.Add(5 * time.Minute), false},
		{"sshk_c", now, false},
		{"sshk_a", now.Add(15 * time.Minute), false},
	} {
		got, err := replicaB.KeySuspended(ctx, tc.key, tc.at)
		if err != nil || got != tc.want {
			t.Errorf("%s at +%s: %v, %v; want %v", tc.key, tc.at.Sub(now), got, err, tc.want)
		}
	}
	purged, err := replicaB.Purge(ctx, now.Add(16*time.Minute), DefaultRetention())
	if err != nil || purged.KeySuspensions != 2 {
		t.Fatalf("purged %+v, %v; want both ended suspensions", purged, err)
	}
}
