//go:build integration

package postgres

import (
	"errors"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/golang-migrate/migrate/v4"
)

const sshKeyWatermarkMigration = 189

const sshKeyWatermarkObjectsSQL = `SELECT (SELECT count(*) FROM information_schema.columns WHERE table_name = 'ssh_keys' AND column_name = 'change_xid')
	+ (SELECT count(*) FROM pg_class WHERE relname = 'idx_ssh_keys_change_xid')
	+ (SELECT count(*) FROM pg_proc WHERE proname = 'ssh_keys_stamp_change')
	+ (SELECT count(*) FROM pg_trigger WHERE tgname = 'ssh_keys_change_stamp')`

// versionBefore is the highest migration below version on disk.
func versionBefore(t *testing.T, version int) uint {
	t.Helper()
	entries, err := os.ReadDir("migrations")
	if err != nil {
		t.Fatal(err)
	}
	var highest uint
	for _, entry := range entries {
		name := entry.Name()
		if number, err := strconv.Atoi(name[:6]); err == nil && strings.HasSuffix(name, ".up.sql") && number < version && uint(number) > highest {
			highest = uint(number)
		}
	}
	return highest
}

// The key watermark migration goes down cleanly, leaving none of its objects,
// and comes up again with all four.
func TestSSHKeyWatermarkMigrationUpDownUp(t *testing.T) {
	ownServer(t)
	store := testStore(t)
	count := func() int {
		var objects int
		if err := store.db.QueryRow(sshKeyWatermarkObjectsSQL).Scan(&objects); err != nil {
			t.Fatal(err)
		}
		return objects
	}
	got := count()
	if got != 4 {
		t.Fatalf("after up %d objects, want 4", got)
	}
	if err := store.migrateTo(versionBefore(t, sshKeyWatermarkMigration)); err != nil {
		t.Fatalf("down: %v", err)
	}
	got = count()
	if got != 0 {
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
	got = count()
	if got != 4 {
		t.Fatalf("after up again %d objects, want 4", got)
	}
}
