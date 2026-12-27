//go:build integration

package schema

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/testutil/heldcommit"
)

// endBackend ends the one backend that matches where, once there is one.
func endBackend(t *testing.T, superDB *sql.DB, terminate string) {
	t.Helper()
	deadline := time.Now().Add(time.Minute)
	for time.Now().Before(deadline) {
		var ended bool
		err := superDB.QueryRow(terminate).Scan(&ended)
		if err == nil && ended {
			return
		}
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			t.Errorf("end the backend: %v", err)
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Error("no backend reached COMMIT")
}

// EXC-1297: the backend is ended while it runs COMMIT, before and after the commit is durable, so no answer comes
// back either way and only the database can say which it was.
func TestIntegration_ExecPostgresAtomic_ABackendEndedDuringCommit(t *testing.T) {
	superDB, appDB, cleanup := setupPG(t)
	defer cleanup()
	if _, err := appDB.Exec(`CREATE TABLE slow (id int);
		CREATE FUNCTION hold() RETURNS trigger LANGUAGE plpgsql AS 'BEGIN PERFORM pg_sleep(60); RETURN NULL; END';
		CREATE CONSTRAINT TRIGGER held AFTER INSERT ON slow DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION hold()`); err != nil {
		t.Fatal(err)
	}
	run := func(script, terminate string) error {
		done := make(chan struct{})
		go func() {
			defer close(done)
			endBackend(t, superDB, terminate)
		}()
		_, err := quickPolicy.ExecPostgresAtomicWithin(context.Background(), appDB, script, 2*time.Minute)
		<-done
		return err
	}

	err := run("INSERT INTO slow VALUES (1)",
		"SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE wait_event = 'PgSleep' AND query ILIKE 'commit%'")
	var rolledBack *CommitRolledBackError
	if !errors.As(err, &rolledBack) {
		t.Errorf("ended before the commit: err = %v", err)
	}

	// A standby that never answers holds COMMIT after the commit is written.
	for _, statement := range []string{"ALTER SYSTEM SET synchronous_standby_names = 'nobody'", "SELECT pg_reload_conf()"} {
		if _, err := superDB.Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	heldcommit.Await(t, superDB)
	// Only the run's own COMMIT: the probe's given-up commit can still be waiting.
	err = run("CREATE TABLE kept (id int)",
		"SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE wait_event = 'SyncRep' AND query ILIKE 'commit%'")
	if err != nil {
		t.Errorf("ended after the commit: err = %v", err)
	}
	var tables int
	if err := appDB.QueryRow("SELECT count(*) FROM pg_tables WHERE tablename = 'kept'").Scan(&tables); err != nil || tables != 1 {
		t.Errorf("kept: %d tables, err %v", tables, err)
	}
}

// An id is asked about only in the database and history it was given in.
func TestIntegration_AskTransaction_TrustsOnlyItsOwnDatabase(t *testing.T) {
	_, appDB, cleanup := setupPG(t)
	defer cleanup()
	tx, err := appDB.Begin()
	if err != nil {
		t.Fatal(err)
	}
	var ref TransactionRef
	if err := tx.QueryRow(transactionRefSQL).Scan(&ref.ID, &ref.Database); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	if got := AskTransaction(ctx, appDB, ref); got != TransactionCommitted {
		t.Errorf("own database: %v", got)
	}
	for _, other := range []string{"1" + ref.Database, ref.Database + "0"} {
		if got := AskTransaction(ctx, appDB, TransactionRef{ID: ref.ID, Database: other}); got != TransactionUnknown {
			t.Errorf("database %q instead of %q: %v", other, ref.Database, got)
		}
	}
}
