package postgres

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

const (
	tryLockSQL = `SELECT pg_try_advisory_lock\(\$1, hashtext\(\$2\)\)`
	unlockSQL  = `SELECT pg_advisory_unlock\(\$1, hashtext\(\$2\)\)`
)

func lockStore(t *testing.T, conns int) (*Store, sqlmock.Sqlmock) {
	t.Helper()
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(conns)
	t.Cleanup(func() { _ = db.Close() })
	return &Store{innerLockDB: db}, mock
}

func granted(got bool) *sqlmock.Rows { return sqlmock.NewRows([]string{"got"}).AddRow(got) }

func TestLockProject_HoldsASlotUntilReleasedAndUnlocksOnTheSameConnection(t *testing.T) {
	store, mock := lockStore(t, 4)
	mock.ExpectQuery(tryLockSQL).WillReturnRows(granted(true))
	mock.ExpectExec(unlockSQL).WillReturnResult(sqlmock.NewResult(0, 0))
	release, err := store.LockProject(context.Background(), "proj-1")
	if err != nil {
		t.Fatal(err)
	}
	if held := len(store.projectLockSlots()); held != 1 {
		t.Fatalf("slots held while locked = %d, want 1", held)
	}
	release()
	if held := len(store.projectLockSlots()); held != 0 {
		t.Fatalf("slots held after release = %d, want 0", held)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestLockProject_WaitsWhileAnotherSessionHoldsTheLockWithoutHoldingASlot(t *testing.T) {
	store, mock := lockStore(t, 4)
	mock.ExpectQuery(tryLockSQL).WillReturnRows(granted(false))
	mock.ExpectQuery(tryLockSQL).WillReturnRows(granted(true))
	mock.ExpectExec(unlockSQL).WillReturnResult(sqlmock.NewResult(0, 0))
	release, err := store.LockProject(context.Background(), "proj-1")
	if err != nil {
		t.Fatal(err)
	}
	release()
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestLockProject_StopsWaitingWhenTheCallerGivesUp(t *testing.T) {
	store, mock := lockStore(t, 4)
	for i := 0; i < 100; i++ {
		mock.ExpectQuery(tryLockSQL).WillReturnRows(granted(false))
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*projectLockPoll/2) // mid-sleep, never on a poll tick
	defer cancel()
	if _, err := store.LockProject(ctx, "proj-1"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want the caller's deadline", err)
	}
	if held := len(store.projectLockSlots()); held != 0 {
		t.Errorf("a refused wait kept %d slots", held)
	}
}

func TestLockProject_AFailedLockQueryIsTheRetryableBusyErrorAndFreesTheSlot(t *testing.T) {
	store, mock := lockStore(t, 4)
	mock.ExpectQuery(tryLockSQL).WillReturnError(errors.New("connection reset"))
	_, err := store.LockProject(context.Background(), "proj-1")
	if !errors.Is(err, storage.ErrPoolBusy) {
		t.Fatalf("err = %v, want ErrPoolBusy", err)
	}
	if held := len(store.projectLockSlots()); held != 0 {
		t.Errorf("a failed query kept %d slots", held)
	}
}

func TestLockProject_AReleaseThatCannotUnlockStillFreesTheSlot(t *testing.T) {
	store, mock := lockStore(t, 4)
	mock.ExpectQuery(tryLockSQL).WillReturnRows(granted(true))
	mock.ExpectExec(unlockSQL).WillReturnError(errors.New("connection reset"))
	release, err := store.LockProject(context.Background(), "proj-1")
	if err != nil {
		t.Fatal(err)
	}
	release()
	if held := len(store.projectLockSlots()); held != 0 {
		t.Errorf("a failed unlock kept %d slots", held)
	}
}

func TestLockProject_RefusesWithBusyWhenEverySlotIsTaken(t *testing.T) {
	store, mock := lockStore(t, 2) // two connections -> one slot
	mock.ExpectQuery(tryLockSQL).WillReturnRows(granted(true))
	mock.ExpectExec(unlockSQL).WillReturnResult(sqlmock.NewResult(0, 0))
	release, err := store.LockProject(context.Background(), "proj-1")
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	_, err = store.LockProject(ctx, "proj-2")
	if !errors.Is(err, storage.ErrPoolBusy) || !strings.Contains(err.Error(), "no free lock slot") {
		t.Fatalf("err = %v, want ErrPoolBusy for no free lock slot", err)
	}
}

func TestLockProject_RefusesWithBusyWhenNoConnectionIsFree(t *testing.T) {
	store, _ := lockStore(t, 2)
	store.innerLockDB.SetMaxOpenConns(1)
	store.projectLockOnce.Do(func() { store.projectLocks = make(chan struct{}, 2) })
	held, err := store.innerLockDB.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := store.LockProject(ctx, "proj-1"); !errors.Is(err, storage.ErrPoolBusy) {
		t.Fatalf("err = %v, want ErrPoolBusy", err)
	}
	if held := len(store.projectLockSlots()); held != 0 {
		t.Errorf("a refused connection kept %d slots", held)
	}
}
