//go:build integration

package postgres

import (
	"errors"
	"testing"

	"github.com/golang-migrate/migrate/v4"
)

const sshEdgeBansMigration = 191

const sshEdgeBansObjectsSQL = `SELECT (SELECT count(*) FROM pg_class WHERE relname IN ('ssh_edge_bans', 'ssh_edge_failures', 'idx_ssh_edge_bans_expires', 'idx_ssh_edge_bans_change_xid', 'idx_ssh_edge_failures_minute', 'idx_ssh_tunnel_sessions_client_opened', 'ssh_key_suspensions', 'idx_ssh_key_suspensions_until'))
	+ (SELECT count(*) FROM pg_proc WHERE proname = 'ssh_edge_bans_stamp_change')
	+ (SELECT count(*) FROM pg_trigger WHERE tgname = 'ssh_edge_bans_change_stamp')`

// The edge-ban migration goes down cleanly, leaving none of its objects, and
// comes up again with all ten.
func TestSSHEdgeBansMigrationUpDownUp(t *testing.T) {
	ownServer(t)
	store := testStore(t)
	count := func() int {
		var objects int
		if err := store.db.QueryRow(sshEdgeBansObjectsSQL).Scan(&objects); err != nil {
			t.Fatal(err)
		}
		return objects
	}
	if got := count(); got != 10 {
		t.Fatalf("after up %d objects, want 10", got)
	}
	if err := store.migrateTo(versionBefore(t, sshEdgeBansMigration)); err != nil {
		t.Fatalf("down: %v", err)
	}
	if got := count(); got != 0 {
		t.Fatalf("after down %d objects remain", got)
	}
	m, err := newMigrator(store.databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = m.Close() }()
	if err := m.Up(); err != nil && !errors.Is(err, migrate.ErrNoChange) {
		t.Fatalf("up again: %v", err)
	}
	if got := count(); got != 10 {
		t.Fatalf("after up again %d objects, want 10", got)
	}
}
