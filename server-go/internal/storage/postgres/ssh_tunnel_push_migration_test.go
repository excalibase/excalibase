//go:build integration

package postgres

import "testing"

const sshTunnelPushMigration = 184

// The push migration goes down cleanly, leaving none of its objects, and comes up again.
func TestSSHTunnelPushMigrationUpDownUp(t *testing.T) {
	ownServer(t)
	store, _ := setupOrgTest(t)
	if err := store.migrateTo(sshTunnelPushMigration - 1); err != nil {
		t.Fatalf("down: %v", err)
	}
	var left int
	if err := store.db.QueryRow(`SELECT (SELECT count(*) FROM pg_class WHERE relname IN ('ssh_tunnel_closures', 'ssh_tunnel_closure_horizon', 'idx_ssh_tunnel_sessions_closed'))
		+ (SELECT count(*) FROM pg_proc WHERE proname = 'ssh_tunnel_notify')
		+ (SELECT count(*) FROM pg_trigger WHERE tgname LIKE 'ssh_tunnel_%')`).Scan(&left); err != nil || left != 0 {
		t.Fatalf("after down %d objects remain, %v", left, err)
	}
	if err := store.migrateToLatest(); err != nil {
		t.Fatalf("up again: %v", err)
	}
	var horizon int
	if err := store.db.QueryRow(`SELECT count(*) FROM ssh_tunnel_closure_horizon`).Scan(&horizon); err != nil || horizon != 1 {
		t.Fatalf("horizon rows %d, %v", horizon, err)
	}
}
