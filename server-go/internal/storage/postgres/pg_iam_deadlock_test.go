//go:build integration

package postgres

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/lib/pq"
)

const (
	deadlockCode    = "40P01"
	pauseTimeout    = 10 * time.Second
	pausePollEvery  = 10 * time.Millisecond
	reconcileQuery  = "WITH wanted"
	settleAfterSkip = 500 * time.Millisecond
)

// pauseMirrorInserts makes the reconcile hold its row locks mid-statement: the insert of a mirror
// row for the org spins in a BEFORE trigger until the returned release is called.
func pauseMirrorInserts(t *testing.T, store *Store, orgID string) (release func()) {
	t.Helper()
	mustExec(t, store, `CREATE TABLE iam_test_gate (open BOOLEAN)`)
	mustExec(t, store, `INSERT INTO iam_test_gate VALUES (true)`)
	mustExec(t, store, `CREATE FUNCTION iam_test_pause() RETURNS TRIGGER AS $$
		DECLARE waited INT := 0;
		BEGIN
			WHILE EXISTS (SELECT 1 FROM iam_test_gate) AND waited < 1000 LOOP
				PERFORM pg_sleep(0.01); waited := waited + 1;
			END LOOP;
			RETURN NEW;
		END $$ LANGUAGE plpgsql`)
	mustExec(t, store, `CREATE TRIGGER iam_test_pause BEFORE INSERT ON iam_attachments
		FOR EACH ROW WHEN (NEW.org_id = '`+orgID+`' AND NEW.source = 'mirror') EXECUTE FUNCTION iam_test_pause()`)
	t.Cleanup(func() {
		mustExec(t, store, `DROP TRIGGER IF EXISTS iam_test_pause ON iam_attachments`)
		mustExec(t, store, `DROP FUNCTION IF EXISTS iam_test_pause()`)
		mustExec(t, store, `DROP TABLE IF EXISTS iam_test_gate`)
	})
	return func() { mustExec(t, store, `DELETE FROM iam_test_gate`) }
}

// waitUntil polls a condition the test cannot observe any other way, such as a backend waiting on a lock.
func waitUntil(t *testing.T, what string, done func() bool) {
	t.Helper()
	deadline := time.Now().Add(pauseTimeout)
	for !done() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(pausePollEvery)
	}
}

func backendWaitingOnLock(store *Store, queryPrefix string) bool {
	var n int
	err := store.db.QueryRow(`SELECT count(*) FROM pg_stat_activity
		WHERE wait_event_type = 'Lock' AND query LIKE $1`, queryPrefix+"%").Scan(&n)
	return err == nil && n > 0
}

func isDeadlock(err error) bool {
	var pqErr *pq.Error
	return errors.As(err, &pqErr) && string(pqErr.Code) == deadlockCode
}

type parentCase struct {
	name       string
	lockParent string
	deleteSQL  string
	seed       func(t *testing.T, store *Store, owner string) (org, user string)
}

func parentCases() []parentCase {
	return []parentCase{
		{"user", `SELECT 1 FROM users WHERE id = 'u-dl' FOR UPDATE`, `DELETE FROM users WHERE id = 'u-dl'`,
			func(t *testing.T, store *Store, owner string) (string, string) {
				seedOrgWithOwner(t, store, "org-dl", owner)
				seedDriftedMember(t, store, "org-dl", "u-dl", domain.OrgRoleAdmin)
				return "org-dl", "u-dl"
			}},
		{"org", `SELECT 1 FROM orgs WHERE id = 'org-dl' FOR UPDATE`, `DELETE FROM orgs WHERE id = 'org-dl'`,
			func(t *testing.T, store *Store, owner string) (string, string) {
				seedOrgWithOwner(t, store, "org-dl", owner)
				seedDriftedMember(t, store, "org-dl", "u-dl", domain.OrgRoleAdmin)
				return "org-dl", "u-dl"
			}},
	}
}

func startReconcile(store *Store) <-chan error {
	out := make(chan error, 1)
	go func() {
		_, err := store.ReconcileIAMMirror(context.Background())
		out <- err
	}()
	return out
}

func startDelete(store *Store, deleteSQL string) <-chan error {
	out := make(chan error, 1)
	go func() {
		_, err := store.db.Exec(deleteSQL)
		out <- err
	}()
	return out
}

func requireClean(t *testing.T, what string, err error) {
	t.Helper()
	if isDeadlock(err) {
		t.Fatalf("%s was a deadlock victim: %v", what, err)
	}
	if err != nil {
		t.Fatalf("%s: %v", what, err)
	}
}

// The delete holds the parent before the reconcile starts, and reaches the member after.
func TestReconcileBesideADeleteThatHoldsTheParentFirst(t *testing.T) {
	ownServer(t)
	for _, c := range parentCases() {
		t.Run(c.name, func(t *testing.T) {
			store, owner := setupOrgTest(t)
			c.seed(t, store, owner)
			tx, err := store.db.Begin()
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback() }()
			if _, err := tx.Exec(c.lockParent); err != nil {
				t.Fatal(err)
			}
			reconciled := startReconcile(store)
			expectNoQueue(t, store)
			deleteAndCommit(t, tx, c.deleteSQL)
			requireClean(t, "reconcile", <-reconciled)
		})
	}
}

// The pass skips the held parent and the run waits for the next, so nothing finishes or queues here.
func expectNoQueue(t *testing.T, store *Store) {
	t.Helper()
	time.Sleep(settleAfterSkip)
	if backendWaitingOnLock(store, reconcileQuery) {
		t.Fatal("the reconcile queued behind the delete's lock")
	}
}

func deleteAndCommit(t *testing.T, tx *sql.Tx, deleteSQL string) {
	t.Helper()
	if _, err := tx.Exec(deleteSQL); err != nil {
		requireClean(t, "delete", err)
	}
	if err := tx.Commit(); err != nil {
		requireClean(t, "delete commit", err)
	}
}

// The reconcile holds its locks, then the delete starts and queues behind them.
func TestReconcileBesideADeleteThatStartsWhileItHoldsItsLocks(t *testing.T) {
	ownServer(t)
	for _, c := range parentCases() {
		t.Run(c.name, func(t *testing.T) {
			store, owner := setupOrgTest(t)
			org, _ := c.seed(t, store, owner)
			release := pauseMirrorInserts(t, store, org)
			reconciled := startReconcile(store)
			waitUntil(t, "the reconcile to reach its insert", func() bool {
				return insertPaused(store)
			})
			deleted := startDelete(store, c.deleteSQL)
			waitUntil(t, "the delete to queue", func() bool {
				return backendWaitingOnLock(store, "DELETE FROM") || len(deleted) > 0
			})
			release()
			requireClean(t, "reconcile", <-reconciled)
			requireClean(t, "delete", <-deleted)
			var left int
			if err := store.db.QueryRow(`SELECT count(*) FROM iam_attachments WHERE org_id = $1 AND user_id = 'u-dl'`, org).Scan(&left); err != nil || left != 0 {
				t.Fatalf("attachments left for the deleted member: %d, %v", left, err)
			}
		})
	}
}

func insertPaused(store *Store) bool {
	var n int
	err := store.db.QueryRow(`SELECT count(*) FROM pg_stat_activity WHERE wait_event = 'PgSleep' AND query LIKE $1`, reconcileQuery+"%").Scan(&n)
	return err == nil && n > 0
}
