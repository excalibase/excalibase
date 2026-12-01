package postgres

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"

	"github.com/excalibase/provisioning-poc/internal/storage"
)

var errDatabaseDown = errors.New("connection refused")

func mockedStore(t *testing.T) (*Store, sqlmock.Sqlmock) {
	t.Helper()
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return &Store{db: db}, mock
}

func sampleConfirmation() storage.MCPConfirmation {
	return storage.MCPConfirmation{
		TokenHash: []byte("h"), UserID: "user-1", Session: "s", Tool: "delete_app",
		Project: "proj-a", TargetID: "web", Expires: time.Date(2026, 12, 1, 12, 5, 0, 0, time.UTC),
	}
}

func expectPutUpTo(mock sqlmock.Sqlmock, user, total int) {
	mock.ExpectBegin()
	mock.ExpectExec(`pg_advisory_xact_lock`).WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec(`DELETE FROM mcp_confirmations WHERE expires_at`).WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectQuery(`SELECT count`).WillReturnRows(sqlmock.NewRows([]string{"user", "total"}).AddRow(user, total))
}

func TestPutKeepsTheTokenAfterTheCaps(t *testing.T) {
	store, mock := mockedStore(t)
	expectPutUpTo(mock, 1, 5)
	mock.ExpectExec(`INSERT INTO mcp_confirmations`).WillReturnResult(sqlmock.NewResult(1, 1))
	mock.ExpectCommit()
	if err := store.PutMCPConfirmation(context.Background(), sampleConfirmation(), time.Now(), 30, 100); err != nil {
		t.Fatal(err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestPutRefusesAtTheCaps(t *testing.T) {
	for name, tc := range map[string]struct {
		user, total int
		want        error
	}{
		"user full":  {30, 31, storage.ErrMCPConfirmUserFull},
		"store full": {1, 100, storage.ErrMCPConfirmStoreFull},
	} {
		store, mock := mockedStore(t)
		expectPutUpTo(mock, tc.user, tc.total)
		mock.ExpectRollback()
		if err := store.PutMCPConfirmation(context.Background(), sampleConfirmation(), time.Now(), 30, 100); !errors.Is(err, tc.want) {
			t.Errorf("%s: %v, want %v", name, err, tc.want)
		}
	}
}

func TestPutReportsEachStepThatFails(t *testing.T) {
	steps := map[string]func(mock sqlmock.Sqlmock){
		"begin": func(mock sqlmock.Sqlmock) { mock.ExpectBegin().WillReturnError(errDatabaseDown) },
		"lock": func(mock sqlmock.Sqlmock) {
			mock.ExpectBegin()
			mock.ExpectExec(`pg_advisory_xact_lock`).WillReturnError(errDatabaseDown)
		},
		"prune": func(mock sqlmock.Sqlmock) {
			mock.ExpectBegin()
			mock.ExpectExec(`pg_advisory_xact_lock`).WillReturnResult(sqlmock.NewResult(0, 0))
			mock.ExpectExec(`DELETE FROM mcp_confirmations`).WillReturnError(errDatabaseDown)
		},
		"count": func(mock sqlmock.Sqlmock) {
			mock.ExpectBegin()
			mock.ExpectExec(`pg_advisory_xact_lock`).WillReturnResult(sqlmock.NewResult(0, 0))
			mock.ExpectExec(`DELETE FROM mcp_confirmations`).WillReturnResult(sqlmock.NewResult(0, 0))
			mock.ExpectQuery(`SELECT count`).WillReturnError(errDatabaseDown)
		},
		"insert": func(mock sqlmock.Sqlmock) {
			expectPutUpTo(mock, 0, 0)
			mock.ExpectExec(`INSERT INTO mcp_confirmations`).WillReturnError(errDatabaseDown)
		},
	}
	for name, expect := range steps {
		store, mock := mockedStore(t)
		expect(mock)
		if err := store.PutMCPConfirmation(context.Background(), sampleConfirmation(), time.Now(), 30, 100); !errors.Is(err, errDatabaseDown) {
			t.Errorf("%s: %v, want the database's error", name, err)
		}
	}
}

func TestTakeSpendsOnlyWhatHashUserAndSessionMatch(t *testing.T) {
	store, mock := mockedStore(t)
	expires := time.Date(2026, 12, 1, 12, 5, 0, 0, time.UTC)
	mock.ExpectQuery(`DELETE FROM mcp_confirmations WHERE token_hash = \$1 AND user_id = \$2 AND session = \$3`).
		WithArgs([]byte("h"), "user-1", "s").
		WillReturnRows(sqlmock.NewRows([]string{"tool", "project_id", "target_id", "expires_at"}).AddRow("delete_app", "proj-a", "web", expires))
	got, ok, err := store.TakeMCPConfirmation(context.Background(), []byte("h"), "user-1", "s")
	if err != nil || !ok || got.Tool != "delete_app" || got.Project != "proj-a" || got.TargetID != "web" || !got.Expires.Equal(expires) {
		t.Fatalf("took %+v ok=%v err=%v", got, ok, err)
	}
	mock.ExpectQuery(`DELETE FROM mcp_confirmations`).WillReturnRows(sqlmock.NewRows([]string{"tool", "project_id", "target_id", "expires_at"}))
	if _, ok, err := store.TakeMCPConfirmation(context.Background(), []byte("h"), "user-2", "s"); ok || err != nil {
		t.Fatalf("a token that does not match was taken: ok=%v err=%v", ok, err)
	}
	mock.ExpectQuery(`DELETE FROM mcp_confirmations`).WillReturnError(errDatabaseDown)
	if _, ok, err := store.TakeMCPConfirmation(context.Background(), []byte("h"), "user-1", "s"); ok || !errors.Is(err, errDatabaseDown) {
		t.Fatalf("a failed take: ok=%v err=%v", ok, err)
	}
}
