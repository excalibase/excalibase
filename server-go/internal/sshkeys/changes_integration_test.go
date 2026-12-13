//go:build integration

package sshkeys_test

import (
	"context"
	"database/sql"
	"strconv"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/credgen"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/sshkeys"
	"github.com/excalibase/provisioning-poc/internal/testutil/pgstore"
)

// An older binary inserts without naming the stamp column.
const oldBinaryInsertSQL = `INSERT INTO ssh_keys (id, user_id, name, algorithm, public_key, fingerprint_sha256, created_at) VALUES ($1, $2, 'old', 'ssh-ed25519', 'AAAA', $3, now())`

type changesFixture struct {
	db       *sql.DB
	platform changesPlatform
	store    *sshkeys.PostgresStore
}

type changesPlatform interface {
	platformStore
	DB() *sql.DB
}

// TestKeysAfter runs every case on one database, emptied between cases.
func TestKeysAfter(t *testing.T) {
	platform := pgstore.New(t)
	seedUser(t, platform, "ssh-a")
	cases := map[string]func(*testing.T, changesFixture){
		"empty cursor is a snapshot of active keys":          emptyCursorIsASnapshot,
		"a delta carries new keys and revokes":               deltaCarriesNewKeysAndTombstones,
		"the deleted-account sweep is served":                deletedAccountSweepIsServed,
		"expiry is carried, expired keys leave the snapshot": expiryIsCarried,
		"a foreign cursor gets a snapshot":                   foreignCursorGetsASnapshot,
		"a row an older binary wrote is served":              servesOldBinaryRow,
		"too many changes become a snapshot":                 tooManyChangesBecomeASnapshot,
		"a late commit is served, late took its id first":    func(t *testing.T, f changesFixture) { lateCommitIsServed(t, f, true) },
		"a late commit is served, early took its id first":   func(t *testing.T, f changesFixture) { lateCommitIsServed(t, f, false) },
		"a long transaction does not delay a revoke":         longTransactionDoesNotDelayARevoke,
	}
	for name, run := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := platform.DB().Exec(`DELETE FROM ssh_keys`); err != nil {
				t.Fatal(err)
			}
			run(t, changesFixture{db: platform.DB(), platform: platform, store: sshkeys.NewPostgresStore(platform.DB(), domain.DefaultSSHKeyLimits())})
		})
	}
}

func (f changesFixture) add(t *testing.T, n int) *sshkeys.Key {
	t.Helper()
	key := newKey(t, "ssh-a", fingerprint(n))
	if err := f.store.Create(credgen.Unchecked(context.Background()), key, baseTime); err != nil {
		t.Fatal(err)
	}
	return key
}

func (f changesFixture) pull(t *testing.T, after string) sshkeys.KeyList {
	t.Helper()
	list, err := f.store.KeysAfter(context.Background(), after)
	if err != nil {
		t.Fatal(err)
	}
	return list
}

func byID(list sshkeys.KeyList) map[string]sshkeys.KeyChange {
	out := map[string]sshkeys.KeyChange{}
	for _, key := range list.Keys {
		out[key.ID] = key
	}
	return out
}

func emptyCursorIsASnapshot(t *testing.T, f changesFixture) {
	kept, revoked := f.add(t, 1), f.add(t, 2)
	if _, err := f.store.Revoke(context.Background(), "ssh-a", revoked.ID, baseTime); err != nil {
		t.Fatal(err)
	}
	list := f.pull(t, "")
	if !list.Snapshot || list.Cursor == "" {
		t.Fatalf("list = %+v", list)
	}
	got := byID(list)
	if len(got) != 1 || got[kept.ID].Fingerprint != kept.Fingerprint || got[kept.ID].Revoked {
		t.Fatalf("snapshot = %+v", list.Keys)
	}
}

func deltaCarriesNewKeysAndTombstones(t *testing.T, f changesFixture) {
	first := f.add(t, 1)
	cursor := f.pull(t, "").Cursor
	delta := f.pull(t, cursor)
	if delta.Snapshot || len(delta.Keys) != 0 {
		t.Fatalf("nothing changed but the delta is %+v", delta)
	}
	second := f.add(t, 2)
	if _, err := f.store.Revoke(context.Background(), "ssh-a", first.ID, baseTime); err != nil {
		t.Fatal(err)
	}
	delta = f.pull(t, cursor)
	got := byID(delta)
	if delta.Snapshot || len(got) != 2 || !got[first.ID].Revoked || got[second.ID].Revoked || got[first.ID].Fingerprint != first.Fingerprint {
		t.Fatalf("delta = %+v", delta)
	}
	again := f.pull(t, delta.Cursor)
	if len(again.Keys) != 0 {
		t.Fatalf("a served change came again: %+v", again.Keys)
	}
}

// The deleted-account sweep revokes through an update, so it is a tombstone too.
func deletedAccountSweepIsServed(t *testing.T, f changesFixture) {
	ctx := credgen.Unchecked(context.Background())
	seedUser(t, f.platform, "ssh-gone")
	key := newKey(t, "ssh-gone", fingerprint(9))
	if err := f.store.Create(ctx, key, baseTime); err != nil {
		t.Fatal(err)
	}
	cursor := f.pull(t, "").Cursor
	if err := f.platform.DeleteUser(ctx, "ssh-gone"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.RevokeForDeletedUsers(ctx, baseTime); err != nil {
		t.Fatal(err)
	}
	delta := f.pull(t, cursor)
	if len(delta.Keys) != 1 || !delta.Keys[0].Revoked {
		t.Fatalf("delta = %+v", delta)
	}
}

// Expiry changes no row: the snapshot leaves an expired key out, and a key
// carries its expiry so the bastion drops it on time by itself.
func expiryIsCarried(t *testing.T, f changesFixture) {
	ctx := credgen.Unchecked(context.Background())
	soon := time.Now().Add(time.Hour).UTC().Truncate(time.Second)
	live := newKey(t, "ssh-a", fingerprint(1))
	live.ExpiresAt = &soon
	if err := f.store.Create(ctx, live, baseTime); err != nil {
		t.Fatal(err)
	}
	past := time.Now().Add(-time.Hour)
	expired := newKey(t, "ssh-a", fingerprint(2))
	expired.ExpiresAt = &past
	if err := f.store.Create(ctx, expired, baseTime); err != nil {
		t.Fatal(err)
	}
	got := byID(f.pull(t, ""))
	if _, ok := got[expired.ID]; ok {
		t.Fatal("an expired key is in the snapshot")
	}
	at := got[live.ID].ExpiresAt
	if at == nil || !at.Equal(soon) {
		t.Fatalf("expiry = %v, want %v", at, soon)
	}
}

// A cursor that is not one of ours, or is ahead of the database, gets a full
// snapshot rather than an empty delta.
func foreignCursorGetsASnapshot(t *testing.T, f changesFixture) {
	f.add(t, 1)
	for _, cursor := range []string{"0", "garbage", "-5", "18446744073709551615", "1e3", " 12"} {
		list := f.pull(t, cursor)
		if !list.Snapshot || len(list.Keys) != 1 {
			t.Errorf("cursor %q: %+v", cursor, list)
		}
	}
}

// A row written by an older binary, which never names the stamp column, is
// still stamped and served.
func servesOldBinaryRow(t *testing.T, f changesFixture) {
	cursor := f.pull(t, "").Cursor
	if _, err := f.db.Exec(oldBinaryInsertSQL, "sshk_00000000000000000000000000000001", "ssh-a", fingerprint(7)); err != nil {
		t.Fatal(err)
	}
	delta := f.pull(t, cursor)
	if len(delta.Keys) != 1 || delta.Keys[0].Fingerprint != fingerprint(7) {
		t.Fatalf("delta = %+v", delta)
	}
}

// More changes than one page answer with a snapshot instead.
func tooManyChangesBecomeASnapshot(t *testing.T, f changesFixture) {
	cursor := f.pull(t, "").Cursor
	for n := range sshkeys.KeyChangesPage + 1 {
		if _, err := f.db.Exec(oldBinaryInsertSQL, "sshk_"+leftPad(n), "ssh-a", fingerprint(1000+n)); err != nil {
			t.Fatal(err)
		}
	}
	list := f.pull(t, cursor)
	if !list.Snapshot || len(list.Keys) != sshkeys.KeyChangesPage+1 {
		t.Fatalf("snapshot=%v keys=%d", list.Snapshot, len(list.Keys))
	}
}

func leftPad(n int) string {
	s := strconv.Itoa(n)
	for len(s) < 32 {
		s = "0" + s
	}
	return s
}

// The interleaving from the plan: the transaction that took its id first
// commits last. A cursor at "the highest id seen" would pass its row for
// good; the xmin watermark serves it on the next pull.
func lateCommitIsServed(t *testing.T, f changesFixture, lateFirst bool) {
	ctx := context.Background()
	cursor := f.pull(t, "").Cursor
	late, err := f.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = late.Rollback() }()
	early, err := f.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = early.Rollback() }()
	first, second := late, early
	if !lateFirst {
		first, second = early, late
	}
	takeXID(t, first)
	takeXID(t, second)
	if _, err := late.Exec(oldBinaryInsertSQL, "sshk_0000000000000000000000000000late", "ssh-a", fingerprint(1)); err != nil {
		t.Fatal(err)
	}
	if _, err := early.Exec(oldBinaryInsertSQL, "sshk_000000000000000000000000000early", "ssh-a", fingerprint(2)); err != nil {
		t.Fatal(err)
	}
	if err := early.Commit(); err != nil {
		t.Fatal(err)
	}
	between := f.pull(t, cursor)
	if _, served := byID(between)["sshk_0000000000000000000000000000late"]; served {
		t.Fatal("an uncommitted key was served")
	}
	if err := late.Commit(); err != nil {
		t.Fatal(err)
	}
	seen := byID(between)
	for key, change := range byID(f.pull(t, between.Cursor)) {
		seen[key] = change
	}
	for _, id := range []string{"sshk_0000000000000000000000000000late", "sshk_000000000000000000000000000early"} {
		if _, ok := seen[id]; !ok {
			t.Fatalf("%s was never served; between=%+v", id, between)
		}
	}
}

func takeXID(t *testing.T, tx *sql.Tx) {
	t.Helper()
	var xid string
	if err := tx.QueryRow(`SELECT pg_current_xact_id()::text`).Scan(&xid); err != nil {
		t.Fatal(err)
	}
}

// A transaction that holds an id and stays open pins the snapshot's xmin. A
// revoke that commits behind it is still served on the very next pull, and
// again on every pull until the holder ends, never only after it ends.
func longTransactionDoesNotDelayARevoke(t *testing.T, f changesFixture) {
	ctx := context.Background()
	key := f.add(t, 1)
	cursor := f.pull(t, "").Cursor
	holder, err := f.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback() }()
	takeXID(t, holder)
	if _, err := f.store.Revoke(ctx, "ssh-a", key.ID, baseTime); err != nil {
		t.Fatal(err)
	}
	held := f.pull(t, cursor)
	if held.Snapshot || !byID(held)[key.ID].Revoked {
		t.Fatalf("the revoke waited for the open transaction: %+v", held)
	}
	again := f.pull(t, held.Cursor)
	if again.Snapshot || len(again.Keys) != 1 || !again.Keys[0].Revoked {
		t.Fatalf("the cursor passed a range an open transaction may still write: %+v", again)
	}
	if err := holder.Rollback(); err != nil {
		t.Fatal(err)
	}
	after := f.pull(t, again.Cursor)
	if after.Snapshot || len(after.Keys) != 1 || !after.Keys[0].Revoked {
		t.Fatalf("after the holder ended: %+v", after)
	}
	if quiet := f.pull(t, after.Cursor); len(quiet.Keys) != 0 {
		t.Fatalf("a served change came again once nothing was open: %+v", quiet)
	}
}
