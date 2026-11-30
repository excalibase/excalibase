package service

import (
	"context"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
)

const lockQuery = "SELECT pg_try_advisory_lock"
const unlockQuery = "SELECT pg_advisory_unlock"

func TestThePostgresLockIsTakenOnOneConnectionAndReleasedWithIt(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	mock.ExpectQuery(lockQuery).WithArgs("snapshot-export:p1").WillReturnRows(sqlmock.NewRows([]string{"ok"}).AddRow(true))
	mock.ExpectQuery(unlockQuery).WithArgs("snapshot-export:p1").WillReturnRows(sqlmock.NewRows([]string{"ok"}).AddRow(true))

	release, ok, err := NewPostgresExportLocker(db).TryLock(context.Background(), "p1")
	if err != nil || !ok {
		t.Fatalf("lock: ok=%v err=%v", ok, err)
	}
	release()
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Error(err)
	}
}

func TestThePostgresLockIsRefusedWhileAnotherReplicaHoldsIt(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	mock.ExpectQuery(lockQuery).WillReturnRows(sqlmock.NewRows([]string{"ok"}).AddRow(false))

	release, ok, err := NewPostgresExportLocker(db).TryLock(context.Background(), "p1")
	if err != nil || ok || release != nil {
		t.Fatalf("got ok=%v err=%v release=%v, want a plain refusal", ok, err, release != nil)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Error(err)
	}
}
