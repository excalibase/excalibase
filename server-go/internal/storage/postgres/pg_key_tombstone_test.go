//go:build integration

package postgres

import (
	"database/sql"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/lib/pq"
)

const tombstoneMigration = 176

func tombstoneCount(t *testing.T, store *Store) int {
	t.Helper()
	return syncInt(t, store, `SELECT count(*) FROM database_key_tombstones`)
}

func issued(t *testing.T, store *Store, key string) bool {
	t.Helper()
	got, err := store.DatabaseKeyEverIssued(key)
	if err != nil {
		t.Fatalf("DatabaseKeyEverIssued(%s): %v", key, err)
	}
	return got
}

func TestDeletedDatabaseKeyIsNeverIssuedAgain(t *testing.T) {
	store := testStore(t)
	if err := store.Create(instanceRow("proj-tomb000001", "org-1")); err != nil {
		t.Fatal(err)
	}
	if err := store.Delete("proj-tomb000001"); err != nil {
		t.Fatal(err)
	}
	if !issued(t, store, "proj-tomb000001") {
		t.Fatal("a deleted key must stay recorded as issued")
	}
	if issued(t, store, "proj-never00001") {
		t.Fatal("a key nobody held is not issued")
	}
	err := store.Create(instanceRow("proj-tomb000001", "org-2"))
	if !errors.Is(err, storage.ErrDatabaseKeyRetired) || !errors.Is(err, storage.ErrProjectExists) {
		t.Fatalf("re-issuing a deleted key: got %v, want ErrDatabaseKeyRetired", err)
	}
	if found, _ := store.FindByProjectID("proj-tomb000001"); found != nil {
		t.Fatal("the refused insert left a row")
	}
}

func TestTombstoneIsBackfilledFromLiveRows(t *testing.T) {
	ownServer(t)
	store := testStore(t)
	if err := store.migrateTo(tombstoneMigration - 1); err != nil {
		t.Fatal(err)
	}
	legacyRow(t, store, "proj-old000001")
	legacyRow(t, store, "proj-old000002")
	if err := store.migrateTo(tombstoneMigration); err != nil {
		t.Fatal(err)
	}
	if !issued(t, store, "proj-old000001") || !issued(t, store, "proj-old000002") || tombstoneCount(t, store) != 2 {
		t.Fatalf("backfill recorded %d keys, want both live ones", tombstoneCount(t, store))
	}
}

// An older binary knows nothing of the table: its plain INSERT and DELETE must still be recorded and checked.
func TestInsertByAnOldBinaryIsRecordedAndChecked(t *testing.T) {
	store := testStore(t)
	legacyRow(t, store, "proj-plain00001")
	if !issued(t, store, "proj-plain00001") {
		t.Fatal("a plain INSERT must be recorded by the database")
	}
	mustExec(t, store, `DELETE FROM database_instances WHERE project_id = 'proj-plain00001'`)
	_, err := store.db.Exec(`INSERT INTO database_instances (project_id, org_id, owner_id, status, project_name, namespace, storage_size, no_database)
		VALUES ('proj-plain00001', 'org-1', 'u-1', 'ACTIVE', 'Again', 'ns-again', '1Gi', FALSE)`)
	var pqErr *pq.Error
	if !errors.As(err, &pqErr) || pqErr.Code != "23505" {
		t.Fatalf("a plain INSERT of a deleted key: got %v, want unique_violation", err)
	}
}

func TestConcurrentInsertsOfOneKeyLetOneWin(t *testing.T) {
	store := testStore(t)
	race := func(key string) (won int, refused []error) {
		var mu sync.Mutex
		var wg sync.WaitGroup
		for i := 0; i < 8; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				err := store.Create(instanceRow(key, "org-1"))
				mu.Lock()
				defer mu.Unlock()
				if err == nil {
					won++
				} else {
					refused = append(refused, err)
				}
			}()
		}
		wg.Wait()
		return won, refused
	}
	if won, refused := race("proj-race000001"); won != 1 || len(refused) != 7 {
		t.Fatalf("fresh key: %d winners, %d refused, want 1 and 7", won, len(refused))
	}
	if err := store.Delete("proj-race000001"); err != nil {
		t.Fatal(err)
	}
	won, refused := race("proj-race000001")
	if won != 0 {
		t.Fatalf("a deleted key was issued again %d times", won)
	}
	for _, err := range refused {
		if !errors.Is(err, storage.ErrDatabaseKeyRetired) {
			t.Fatalf("refusal = %v, want ErrDatabaseKeyRetired", err)
		}
	}
}

// In-place restore, a retried failed provision and every status step update the row of the same key; none inserts it again.
func TestUpdatesOfALiveKeyNeverTouchTheTombstone(t *testing.T) {
	store := testStore(t)
	inst := instanceRow("proj-live000001", "org-1")
	if err := store.Create(inst); err != nil {
		t.Fatal(err)
	}
	inst.Status, inst.FailureReason = "FAILED", "boom"
	if err := store.Update(inst); err != nil {
		t.Fatalf("update of a live key: %v", err)
	}
	inst.Status = "ACTIVE"
	if err := store.UpdateIfStatus(inst, "FAILED"); err != nil {
		t.Fatalf("retry of a failed provision: %v", err)
	}
	if tombstoneCount(t, store) != 1 {
		t.Fatalf("%d tombstones after updates, want 1", tombstoneCount(t, store))
	}
}

func TestRenamingAKeyIsRecordedAndCannotTakeADeletedKey(t *testing.T) {
	store := testStore(t)
	legacyRow(t, store, "proj-gone000001")
	mustExec(t, store, `DELETE FROM database_instances WHERE project_id = 'proj-gone000001'`)
	legacyRow(t, store, "proj-rename0001")
	if _, err := store.db.Exec(`UPDATE database_instances SET project_id = 'proj-gone000001' WHERE project_id = 'proj-rename0001'`); err == nil {
		t.Fatal("a rename onto a deleted key must be refused")
	}
	mustExec(t, store, `UPDATE database_instances SET project_id = 'proj-fresh00001' WHERE project_id = 'proj-rename0001'`)
	if !issued(t, store, "proj-fresh00001") || !issued(t, store, "proj-rename0001") {
		t.Fatal("both the old and the new key stay recorded")
	}
}

func TestTombstoneHoldsOnlyKeyAndTimeAndHasNoForeignKey(t *testing.T) {
	store := testStore(t)
	cols := syncInt(t, store, `SELECT count(*) FROM information_schema.columns WHERE table_name = 'database_key_tombstones' AND column_name IN ('database_key', 'issued_at')`)
	all := syncInt(t, store, `SELECT count(*) FROM information_schema.columns WHERE table_name = 'database_key_tombstones'`)
	fks := syncInt(t, store, `SELECT count(*) FROM information_schema.table_constraints WHERE table_name = 'database_key_tombstones' AND constraint_type = 'FOREIGN KEY'`)
	if cols != 2 || all != 2 || fks != 0 {
		t.Fatalf("columns %d of %d, foreign keys %d: want exactly key and time, no foreign key", cols, all, fks)
	}
}

// permitKeyReuse lets a test re-insert a deleted key, to exercise the container rules for a re-insert
// that a database without the tombstone allowed. No flow on main re-inserts a key.
func permitKeyReuse(t *testing.T, store *Store) {
	t.Helper()
	mustExec(t, store, `DROP TRIGGER dbi_refuse_issued_key ON database_instances`)
}

const (
	deleteInstanceSQL   = `DELETE FROM database_instances WHERE project_id = $1`
	insertPlainSQL      = `INSERT INTO database_instances (project_id, org_id, owner_id, status, project_name, namespace, storage_size, no_database) VALUES ($1, 'org-1', 'u-1', 'ACTIVE', 'Again', 'ns-' || $1, '1Gi', FALSE)`
	renameInstanceSQL   = `UPDATE database_instances SET project_id = $2 WHERE project_id = $1`
	blockedSessionCount = `SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock' AND pid <> pg_backend_pid()`
)

// openDelete deletes key in a transaction that stays open, like Store.Delete does while it works through its tables.
func openDelete(t *testing.T, store *Store, key string) *sql.Tx {
	t.Helper()
	tx, err := store.seed().Begin()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(deleteInstanceSQL, key); err != nil {
		t.Fatal(err)
	}
	return tx
}

// startBlocked runs a write on its own connection and returns once the database reports a session waiting on a lock.
func startBlocked(t *testing.T, store *Store, query string, args ...any) <-chan error {
	t.Helper()
	done := make(chan error, 1)
	go func() {
		_, err := store.seed().Exec(query, args...)
		done <- err
	}()
	deadline := time.Now().Add(20 * time.Second)
	for syncInt(t, store, blockedSessionCount) == 0 {
		select {
		case err := <-done:
			t.Fatalf("the write finished instead of waiting for the open delete: %v", err)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatal("the write never waited on the open delete")
		}
		time.Sleep(20 * time.Millisecond)
	}
	return done
}

func awaitWrite(t *testing.T, done <-chan error) error {
	t.Helper()
	select {
	case err := <-done:
		return err
	case <-time.After(20 * time.Second):
		t.Fatal("the blocked write never finished")
		return nil
	}
}

func requireUniqueViolation(t *testing.T, err error, what string) *pq.Error {
	t.Helper()
	var pqErr *pq.Error
	if !errors.As(err, &pqErr) || pqErr.Code != "23505" {
		t.Fatalf("%s: got %v, want unique_violation", what, err)
	}
	return pqErr
}

func TestInsertWaitsForAnOpenDeleteThenIsRefused(t *testing.T) {
	store := testStore(t)
	legacyRow(t, store, "proj-open000001")
	tx := openDelete(t, store, "proj-open000001")
	done := startBlocked(t, store, insertPlainSQL, "proj-open000001")
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	pqErr := requireUniqueViolation(t, awaitWrite(t, done), "insert of a key whose delete just committed")
	if pqErr.Constraint != "database_key_tombstones_pkey" {
		t.Fatalf("refused by %q, want the tombstone", pqErr.Constraint)
	}
	if found, _ := store.FindByProjectID("proj-open000001"); found != nil {
		t.Fatal("a deleted key was issued again")
	}
}

func TestInsertWaitsForAnOpenDeleteThatRollsBack(t *testing.T) {
	store := testStore(t)
	legacyRow(t, store, "proj-back000001")
	tx := openDelete(t, store, "proj-back000001")
	done := startBlocked(t, store, insertPlainSQL, "proj-back000001")
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	pqErr := requireUniqueViolation(t, awaitWrite(t, done), "insert of a key whose delete rolled back")
	if pqErr.Constraint != "database_instances_pkey" {
		t.Fatalf("refused by %q, want the ordinary primary key", pqErr.Constraint)
	}
}

func TestRenameWaitsForAnOpenDeleteThenIsRefused(t *testing.T) {
	store := testStore(t)
	legacyRow(t, store, "proj-rgone00001")
	legacyRow(t, store, "proj-rmove00001")
	tx := openDelete(t, store, "proj-rgone00001")
	done := startBlocked(t, store, renameInstanceSQL, "proj-rmove00001", "proj-rgone00001")
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	requireUniqueViolation(t, awaitWrite(t, done), "rename onto a key whose delete just committed")
	if found, _ := store.FindByProjectID("proj-rgone00001"); found != nil {
		t.Fatal("a deleted key was taken by a rename")
	}
}

func TestRenameWaitsForAnOpenDeleteThatRollsBack(t *testing.T) {
	store := testStore(t)
	legacyRow(t, store, "proj-rkeep00001")
	legacyRow(t, store, "proj-rmove00002")
	tx := openDelete(t, store, "proj-rkeep00001")
	done := startBlocked(t, store, renameInstanceSQL, "proj-rmove00002", "proj-rkeep00001")
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	pqErr := requireUniqueViolation(t, awaitWrite(t, done), "rename onto a key whose delete rolled back")
	if pqErr.Constraint != "database_instances_pkey" {
		t.Fatalf("refused by %q, want the ordinary primary key", pqErr.Constraint)
	}
}

// Rolling the migration back and forward again must not make a deleted key reusable.
func TestDeletedKeyStaysRefusedAfterDownAndUp(t *testing.T) {
	ownServer(t)
	store := testStore(t)
	if err := store.Create(instanceRow("proj-cycle000001", "org-1")); err != nil {
		t.Fatal(err)
	}
	if err := store.Delete("proj-cycle000001"); err != nil {
		t.Fatal(err)
	}
	if err := store.migrateTo(tombstoneMigration - 1); err != nil {
		t.Fatal(err)
	}
	if err := store.migrateTo(tombstoneMigration); err != nil {
		t.Fatal(err)
	}
	if !issued(t, store, "proj-cycle000001") {
		t.Fatal("down then up forgot a deleted key")
	}
	if err := store.Create(instanceRow("proj-cycle000001", "org-2")); !errors.Is(err, storage.ErrDatabaseKeyRetired) {
		t.Fatalf("re-issuing after down and up: got %v, want ErrDatabaseKeyRetired", err)
	}
}
