//go:build integration

package sshtunnel

import (
	"context"
	"database/sql"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/testutil/pgstore"
)

func closureStore(t *testing.T) (*PostgresStore, *sql.DB) {
	t.Helper()
	platform := pgstore.New(t)
	return NewPostgresStore(platform.DB()), platform.DB()
}

func readAfter(t *testing.T, store *PostgresStore, cursor string) Batch {
	t.Helper()
	batch, err := store.ClosuresAfter(context.Background(), cursor)
	must(t, err)
	return batch
}

// openTx begins a transaction that already holds a transaction id, as a write would.
func openTx(t *testing.T, db *sql.DB) *sql.Tx {
	t.Helper()
	tx, err := db.BeginTx(context.Background(), nil)
	must(t, err)
	t.Cleanup(func() { _ = tx.Rollback() })
	_, err = tx.Exec(`SELECT pg_current_xact_id()`)
	must(t, err)
	return tx
}

func recordIn(t *testing.T, tx *sql.Tx, id string) {
	t.Helper()
	_, err := tx.Exec(recordClosuresSQL, "{"+id+"}", "test")
	must(t, err)
}

// A transaction that began first holds back every row after it, whatever their ids: its own row,
// though it commits last, is never behind a cursor already handed out.
func TestClosureLog_ATransactionStillOpenHoldsTheCursorBehindIt(t *testing.T) {
	store, db := closureStore(t)
	cursor := readAfter(t, store, "").Cursor
	early := openTx(t, db)
	recordNow(t, db, "sshs_later")
	held := readAfter(t, store, cursor)
	if len(held.Close) != 0 || held.Resync {
		t.Fatalf("served past an open transaction: %+v", held)
	}
	recordIn(t, early, "sshs_early")
	must(t, early.Commit())
	got := readAfter(t, store, held.Cursor)
	if !slices.Equal(got.Close, []string{"sshs_early", "sshs_later"}) || got.Resync {
		t.Fatalf("after the early transaction committed: %+v", got)
	}
	if again := readAfter(t, store, got.Cursor); len(again.Close) != 0 {
		t.Fatalf("served twice: %+v", again)
	}
}

// A row with a lower id whose transaction commits later is held back until it commits.
func TestClosureLog_ALowerIdCommittedLaterIsNotSkipped(t *testing.T) {
	store, db := closureStore(t)
	cursor := readAfter(t, store, "").Cursor
	lower := openTx(t, db)
	recordIn(t, lower, "sshs_lower")
	higher := openTx(t, db)
	recordIn(t, higher, "sshs_higher")
	must(t, higher.Commit())
	held := readAfter(t, store, cursor)
	if len(held.Close) != 0 {
		t.Fatalf("served the higher id first: %+v", held)
	}
	must(t, lower.Commit())
	if got := readAfter(t, store, held.Cursor); !slices.Equal(got.Close, []string{"sshs_lower", "sshs_higher"}) {
		t.Fatalf("got %+v", got)
	}
}

func TestClosureLog_ARecordedResyncAsksForAFullRecheck(t *testing.T) {
	store, _ := closureStore(t)
	cursor := readAfter(t, store, "").Cursor
	must(t, store.RecordResync(context.Background(), "test"))
	got := readAfter(t, store, cursor)
	if !got.Resync || got.Cursor == cursor {
		t.Fatalf("got %+v", got)
	}
	if next := readAfter(t, store, got.Cursor); next.Resync {
		t.Fatalf("the cursor it handed out resynced again: %+v", next)
	}
}

func TestClosureLog_AMissingOrForeignCursorAsksForAFullRecheck(t *testing.T) {
	store, _ := closureStore(t)
	now := readAfter(t, store, "").Cursor
	ahead, err := strconv.ParseUint(now, 10, 64)
	must(t, err)
	for _, cursor := range []string{"", "garbage", "-1", "1.5", "0", strconv.FormatUint(ahead+1000, 10)} {
		if got := readAfter(t, store, cursor); !got.Resync || got.Cursor == "" {
			t.Errorf("cursor %q: %+v", cursor, got)
		}
	}
}

// More rows behind a cursor than one page holds: the poll rechecks everything instead.
func TestClosureLog_MoreThanAPageAsksForAFullRecheck(t *testing.T) {
	store, db := closureStore(t)
	cursor := readAfter(t, store, "").Cursor
	_, err := db.Exec(`INSERT INTO ssh_tunnel_closures (session_ids, reason) SELECT ARRAY['sshs_' || n], 'test' FROM generate_series(1, $1) AS n`, closurePage+1)
	must(t, err)
	if got := readAfter(t, store, cursor); !got.Resync {
		t.Fatalf("got %d ids, no resync", len(got.Close))
	}
}

// Closures past retention are removed; a cursor from before them may have missed one and rechecks,
// a cursor from after them does not.
func TestClosureLog_APurgeRemovesOldClosuresAndResyncsCursorsBehindThem(t *testing.T) {
	store, db := closureStore(t)
	ctx := context.Background()
	old := readAfter(t, store, "").Cursor
	recordNow(t, db, "sshs_old")
	_, err := db.Exec(`UPDATE ssh_tunnel_closures SET created_at = now() - interval '2 hours'`)
	must(t, err)
	fresh := readAfter(t, store, old).Cursor
	purged, err := store.Purge(ctx, time.Now(), DefaultRetention())
	must(t, err)
	if purged.Closures != 1 {
		t.Fatalf("purged %+v", purged)
	}
	if got := readAfter(t, store, old); !got.Resync {
		t.Fatalf("a cursor behind a removed closure: %+v", got)
	}
	if got := readAfter(t, store, fresh); got.Resync {
		t.Fatalf("a cursor after the removed closure: %+v", got)
	}
	if again, err := store.Purge(ctx, time.Now(), DefaultRetention()); err != nil || again.Closures != 0 {
		t.Fatalf("a second purge: %+v %v", again, err)
	}
}

func recordNow(t *testing.T, db *sql.DB, id string) {
	t.Helper()
	_, err := db.Exec(recordClosuresSQL, "{"+id+"}", "test")
	must(t, err)
}

// The push closes and records in one transaction, and only what it closed: a second replica pushing the
// same change, or a session the bastion already reported closed, records nothing more.
func TestClosureLog_APushRecordsEachClosureOnceWithItsClose(t *testing.T) {
	platform := pgstore.New(t)
	store := NewPostgresStore(platform.DB())
	ctx := context.Background()
	pushed, gone := openSession(t, store, keyX), openSession(t, store, keyX)
	must(t, store.CloseSessions(ctx, []Close{{SessionID: gone.ID, Reason: "client_gone"}}))
	cursor := readAfter(t, store, "").Cursor
	closes := []Close{{SessionID: pushed.ID, Reason: "recheck:forbidden"}, {SessionID: gone.ID, Reason: "recheck:forbidden"}}
	first, err := store.CloseAndRecord(ctx, closes, string(KindKeyRevoked))
	must(t, err)
	second, err := store.CloseAndRecord(ctx, closes, string(KindKeyRevoked))
	must(t, err)
	if !slices.Equal(first, []string{pushed.ID}) || len(second) != 0 {
		t.Fatalf("first %v, second %v", first, second)
	}
	if got := readAfter(t, store, cursor); !slices.Equal(got.Close, []string{pushed.ID}) || got.Resync {
		t.Fatalf("served %+v", got)
	}
	var rows int
	must(t, platform.DB().QueryRow(`SELECT count(*) FROM ssh_tunnel_closures WHERE NOT resync`).Scan(&rows))
	if rows != 1 {
		t.Fatalf("%d closure rows, want 1", rows)
	}
}

// A transaction open past the retention holds the watermark: closures above it are not removed, so a
// poll held behind it keeps waiting instead of being told to recheck on every turn.
func TestClosureLog_APurgeLeavesClosuresAboveTheWatermarkAlone(t *testing.T) {
	store, db := closureStore(t)
	ctx := context.Background()
	held := openTx(t, db)
	cursor := readAfter(t, store, "").Cursor
	recordNow(t, db, "sshs_above")
	_, err := db.Exec(`UPDATE ssh_tunnel_closures SET created_at = now() - interval '2 hours'`)
	must(t, err)
	_, err = store.Purge(ctx, time.Now(), DefaultRetention())
	must(t, err)
	for turn := range 3 {
		got := readAfter(t, store, cursor)
		if got.Resync || len(got.Close) != 0 {
			t.Fatalf("poll %d behind the open transaction: %+v", turn, got)
		}
		cursor = got.Cursor
	}
	must(t, held.Commit())
	if got := readAfter(t, store, cursor); got.Resync || !slices.Equal(got.Close, []string{"sshs_above"}) {
		t.Fatalf("after the transaction ended: %+v", got)
	}
}
