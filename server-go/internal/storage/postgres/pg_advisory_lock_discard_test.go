package postgres

import (
	"context"
	"errors"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
)

// A lock query that fails after Postgres granted the lock (a cancelled caller)
// leaves the session holding it. The connection must be destroyed, not pooled,
// or the key stays held for as long as the pool keeps that session.
func TestAnAcquireThatFailsMidQueryDestroysItsConnection(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	mock.ExpectQuery("pg_try_advisory_lock").WillReturnError(errors.New("context canceled"))

	if _, _, err := NewAdvisoryLock(db, 7).Acquire(context.Background()); err == nil {
		t.Fatal("a failed lock query must be an error")
	}
	if open := db.Stats().OpenConnections; open != 0 {
		t.Errorf("%d connection(s) went back to the pool; it may still hold the lock", open)
	}
}

// An unlock that fails may leave the lock held on the session; pooling that
// connection would keep the key busy until the pool recycles it.
func TestAReleaseWhoseUnlockFailsDestroysItsConnection(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	mock.ExpectQuery("pg_try_advisory_lock").WillReturnRows(sqlmock.NewRows([]string{"ok"}).AddRow(true))
	mock.ExpectExec("pg_advisory_unlock").WillReturnError(errors.New("connection reset"))

	lease, ok, err := NewAdvisoryLock(db, 7).Acquire(context.Background())
	if err != nil || !ok {
		t.Fatalf("acquire: ok=%v err=%v", ok, err)
	}
	if err := lease.Release(context.Background()); err == nil {
		t.Fatal("a failed unlock must be reported")
	}
	if open := db.Stats().OpenConnections; open != 0 {
		t.Errorf("%d connection(s) went back to the pool; it may still hold the lock", open)
	}
}
