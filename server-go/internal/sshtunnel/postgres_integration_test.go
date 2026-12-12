//go:build integration

package sshtunnel

import (
	"context"
	"database/sql"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/testutil/pgstore"
)

func openSession(t *testing.T, store *PostgresStore, keyID string) Session {
	t.Helper()
	id, err := NewSessionID()
	if err != nil {
		t.Fatal(err)
	}
	session := Session{ID: id, KeyID: keyID, Fingerprint: fpX, UserID: userX, ProjectID: projectP,
		Engine: domain.SSHEngineMySQL, Port: domain.SSHPortMySQL, ClientIP: clientAddr}
	if err := store.OpenSession(context.Background(), session); err != nil {
		t.Fatal(err)
	}
	return session
}

func seedKeyRow(t *testing.T, db *sql.DB, keyID, userID string) {
	t.Helper()
	if _, err := db.Exec(`INSERT INTO ssh_keys (id, user_id, name, algorithm, public_key, fingerprint_sha256) VALUES ($1, $2, 'laptop', 'ssh-ed25519', 'AAAA', $3)`,
		keyID, userID, "SHA256:"+keyID); err != nil {
		t.Fatal(err)
	}
}

func TestPostgresStore_AnOpenedSessionReadsBackAndMarksTheKeyUsed(t *testing.T) {
	platform := pgstore.New(t)
	store := NewPostgresStore(platform.DB())
	ctx := context.Background()
	if err := platform.CreateUser(ctx, &domain.User{ID: userX, Username: userX, Email: "x@example.test", PasswordHash: "x", Role: "user", Active: true}); err != nil {
		t.Fatal(err)
	}
	seedKeyRow(t, platform.DB(), keyX, userX)
	session := openSession(t, store, keyX)

	got, err := store.Sessions(ctx, []string{session.ID, "sshs_00000000000000000000000000000000"})
	if err != nil || len(got) != 1 || got[0].Session != session || got[0].Closed {
		t.Fatalf("read %+v, %v", got, err)
	}
	var email, lastIP string
	var lastUsed sql.NullTime
	if err := platform.DB().QueryRow(`SELECT user_email_copy FROM ssh_tunnel_sessions WHERE id = $1`, session.ID).Scan(&email); err != nil || email != "x@example.test" {
		t.Fatalf("email copy %q, %v", email, err)
	}
	if err := platform.DB().QueryRow(`SELECT last_used_at, last_used_ip FROM ssh_keys WHERE id = $1`, keyX).Scan(&lastUsed, &lastIP); err != nil ||
		!lastUsed.Valid || lastIP != clientAddr {
		t.Fatalf("key last use %v %q, %v", lastUsed, lastIP, err)
	}
}

// The first close wins its time and reason; byte counts only grow.
func TestPostgresStore_TheFirstCloseWinsAndBytesOnlyGrow(t *testing.T) {
	platform := pgstore.New(t)
	store := NewPostgresStore(platform.DB())
	ctx := context.Background()
	session := openSession(t, store, keyX)
	if err := store.CloseSessions(ctx, []Close{{SessionID: session.ID, Reason: "recheck:forbidden"}}); err != nil {
		t.Fatal(err)
	}
	if err := store.CloseSessions(ctx, []Close{{SessionID: session.ID, BytesIn: 100, BytesOut: 200, Reason: "client"}}); err != nil {
		t.Fatal(err)
	}
	if err := store.CloseSessions(ctx, []Close{{SessionID: session.ID, BytesIn: 5, BytesOut: 5, Reason: "client"}}); err != nil {
		t.Fatal(err)
	}
	var reason string
	var in, out int64
	if err := platform.DB().QueryRow(`SELECT close_reason, bytes_in, bytes_out FROM ssh_tunnel_sessions WHERE id = $1 AND closed_at IS NOT NULL`, session.ID).
		Scan(&reason, &in, &out); err != nil || reason != "recheck:forbidden" || in != 100 || out != 200 {
		t.Fatalf("reason %q in %d out %d, %v", reason, in, out, err)
	}
	got, err := store.Sessions(ctx, []string{session.ID})
	if err != nil || len(got) != 1 || !got[0].Closed {
		t.Fatalf("read %+v, %v", got, err)
	}
}

// Rows recorded in one minute are capped, exactly, however many replicas report at once.
func TestPostgresStore_AuthEventsAreCappedPerMinuteAndTheRestCounted(t *testing.T) {
	platform := pgstore.New(t)
	store := NewPostgresStore(platform.DB())
	const perMinute, writers, each = 25, 10, 5
	var wg sync.WaitGroup
	var mu sync.Mutex
	droppedTotal := 0
	for range writers {
		wg.Go(func() {
			events := make([]AuthEvent, each)
			for i := range events {
				events[i] = AuthEvent{At: time.Now().Truncate(time.Minute), Outcome: OutcomeAuthFailed, Reason: "bad_signature", ClientIP: clientAddr, Count: 1}
			}
			dropped, err := store.RecordAuthEvents(context.Background(), events, perMinute)
			if err != nil {
				t.Error(err)
			}
			mu.Lock()
			droppedTotal += dropped
			mu.Unlock()
		})
	}
	wg.Wait()
	// A run that crosses a minute boundary may fill two minutes; none holds more than the cap.
	var rows, busiest, overflow int64
	if err := platform.DB().QueryRow(`SELECT COALESCE(sum(n), 0), COALESCE(max(n), 0) FROM (SELECT count(*) AS n FROM ssh_auth_events GROUP BY date_trunc('minute', recorded_at)) m`).
		Scan(&rows, &busiest); err != nil {
		t.Fatal(err)
	}
	if err := platform.DB().QueryRow(`SELECT COALESCE(sum(dropped), 0) FROM ssh_auth_event_overflow`).Scan(&overflow); err != nil {
		t.Fatal(err)
	}
	if busiest != perMinute || rows+int64(droppedTotal) != writers*each || overflow != int64(droppedTotal) {
		t.Fatalf("rows %d (busiest minute %d, cap %d), dropped %d, overflow %d", rows, busiest, perMinute, droppedTotal, overflow)
	}
}

// A row the cap turns away adds the refusals it counts to the overflow, not 1.
func TestPostgresStore_OverflowCountsTheRefusalsInDroppedRows(t *testing.T) {
	platform := pgstore.New(t)
	store := NewPostgresStore(platform.DB())
	minute := time.Now().Truncate(time.Minute)
	events := []AuthEvent{
		{At: minute, Outcome: OutcomeOpenRefused, Reason: "forbidden", Count: 500},
		{At: minute, Outcome: OutcomeAuthFailed, Reason: "bad_signature", ClientIP: clientAddr, Count: 1},
		{At: minute, Outcome: OutcomeAuthFailed, Reason: "bad_signature", ClientIP: clientAddr, Count: 7},
		{At: minute, Outcome: OutcomeAuthFailed, Reason: "bad_signature", ClientIP: clientAddr, Count: 5},
	}
	dropped, err := store.RecordAuthEvents(context.Background(), events, 2)
	if err != nil {
		t.Fatal(err)
	}
	var overflow int64
	if err := platform.DB().QueryRow(`SELECT COALESCE(sum(dropped), 0) FROM ssh_auth_event_overflow`).Scan(&overflow); err != nil {
		t.Fatal(err)
	}
	if dropped != 12 || overflow != 12 {
		t.Fatalf("dropped %d, overflow %d, want 12", dropped, overflow)
	}
}

func TestPostgresStore_PurgeDropsOldRowsAndClosesLostSessions(t *testing.T) {
	platform := pgstore.New(t)
	store := NewPostgresStore(platform.DB())
	ctx := context.Background()
	old, lost, fresh := openSession(t, store, keyX), openSession(t, store, keyX), openSession(t, store, keyX)
	db := platform.DB()
	mustExec(t, db, `UPDATE ssh_tunnel_sessions SET opened_at = now() - interval '91 days', closed_at = now() - interval '91 days' WHERE id = $1`, old.ID)
	mustExec(t, db, `UPDATE ssh_tunnel_sessions SET checked_at = now() - interval '10 minutes' WHERE id = $1`, lost.ID)
	mustExec(t, db, `INSERT INTO ssh_auth_events (ts, recorded_at, outcome, client_ip) VALUES (now() - interval '15 days', now() - interval '15 days', 'auth_failed', '203.0.113.1'), (now(), now(), 'auth_failed', '203.0.113.2')`)
	mustExec(t, db, `INSERT INTO ssh_auth_event_overflow (minute, dropped) VALUES (date_trunc('minute', now() - interval '15 days'), 3), (date_trunc('minute', now()), 1)`)

	purged, err := store.Purge(ctx, time.Now(), DefaultRetention())
	if err != nil {
		t.Fatal(err)
	}
	if purged.Sessions != 1 || purged.Events != 1 || purged.Lost != 1 {
		t.Fatalf("purged %+v", purged)
	}
	got, err := store.Sessions(ctx, []string{old.ID, lost.ID, fresh.ID})
	if err != nil || len(got) != 2 {
		t.Fatalf("left %+v, %v", got, err)
	}
	for _, s := range got {
		if (s.ID == lost.ID) != s.Closed {
			t.Errorf("session %s closed=%v", s.ID, s.Closed)
		}
	}
	var overflowRows int
	if err := db.QueryRow(`SELECT count(*) FROM ssh_auth_event_overflow`).Scan(&overflowRows); err != nil || overflowRows != 1 {
		t.Fatalf("overflow rows %d, %v", overflowRows, err)
	}
}

func TestPostgresStore_MarkCheckedKeepsASessionFromBeingLost(t *testing.T) {
	platform := pgstore.New(t)
	store := NewPostgresStore(platform.DB())
	ctx := context.Background()
	session := openSession(t, store, keyX)
	mustExec(t, platform.DB(), `UPDATE ssh_tunnel_sessions SET checked_at = now() - interval '10 minutes' WHERE id = $1`, session.ID)
	if err := store.MarkChecked(ctx, []string{session.ID}); err != nil {
		t.Fatal(err)
	}
	if purged, err := store.Purge(ctx, time.Now(), DefaultRetention()); err != nil || purged.Lost != 0 {
		t.Fatalf("purged %+v, %v", purged, err)
	}
}

func mustExec(t *testing.T, db *sql.DB, statement string, args ...any) {
	t.Helper()
	if _, err := db.Exec(statement, args...); err != nil {
		t.Fatal(err)
	}
}

// A push runs this query on every replica for every notification, so it must
// not read the sessions kept for 90 days: only the open rows and the minute of
// rechecked closes.
func TestPostgresStore_TheScopeQueryDoesNotScanTheSessionHistory(t *testing.T) {
	platform := pgstore.New(t)
	db := platform.DB()
	mustExec(t, db, `INSERT INTO ssh_tunnel_sessions (id, key_id, key_fingerprint, user_id, project_id, engine, port, client_ip, opened_at, closed_at, close_reason)
		SELECT 'sshs_h' || g, 'sshk_h' || (g % 500), 'fp', 'user-h' || (g % 500), 'proj-h' || (g % 200), 'postgres', 5432, '198.51.100.7',
		now() - interval '30 days' + g * interval '1 second', now() - interval '29 days' + g * interval '1 second', 'client closed'
		FROM generate_series(1, 200000) g`)
	mustExec(t, db, `INSERT INTO ssh_tunnel_sessions (id, key_id, key_fingerprint, user_id, project_id, engine, port, client_ip)
		SELECT 'sshs_o' || g, 'sshk_o' || g, 'fp', 'user-o' || g, 'proj-o' || (g % 10), 'postgres', 5432, '198.51.100.8' FROM generate_series(1, 50) g`)
	mustExec(t, db, `ANALYZE ssh_tunnel_sessions`)
	for name, args := range map[string][]any{
		"key":     {false, "sshk_o1", "", "", ""},
		"user":    {false, "", "user-o1", "", ""},
		"project": {false, "", "", "proj-o1", ""},
	} {
		rows, err := db.Query(`EXPLAIN `+openInScopeSQL, args...)
		if err != nil {
			t.Fatal(err)
		}
		var plan string
		for rows.Next() {
			var line string
			if err := rows.Scan(&line); err != nil {
				t.Fatal(err)
			}
			plan += line + "\n"
		}
		rows.Close()
		if strings.Contains(plan, "Seq Scan on ssh_tunnel_sessions") {
			t.Errorf("%s scope scans the whole table:\n%s", name, plan)
		}
	}
}
