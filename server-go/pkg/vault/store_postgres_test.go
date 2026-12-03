package vault

import (
	"errors"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
)

func mockStore(t *testing.T) (*PostgresStore, sqlmock.Sqlmock) {
	t.Helper()
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return NewPostgresStore(db), mock
}

func TestPostgresPutBarrierIfAbsentReportsWhetherItWrote(t *testing.T) {
	store, mock := mockStore(t)
	mock.ExpectExec("INSERT INTO vault_barrier .* ON CONFLICT \\(id\\) DO NOTHING").
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec("INSERT INTO vault_barrier .* ON CONFLICT \\(id\\) DO NOTHING").
		WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec("INSERT INTO vault_barrier").WillReturnError(errors.New("down"))

	if created, err := store.PutBarrierIfAbsent([]byte("a"), []byte("m")); err != nil || !created {
		t.Fatalf("first = %v, %v", created, err)
	}
	if created, err := store.PutBarrierIfAbsent([]byte("a"), []byte("m")); err != nil || created {
		t.Fatalf("second = %v, %v", created, err)
	}
	if _, err := store.PutBarrierIfAbsent([]byte("a"), []byte("m")); err == nil {
		t.Fatal("a database error must surface")
	}
}

func TestPostgresReplaceBarrierMatchesTheOldBarrier(t *testing.T) {
	store, mock := mockStore(t)
	mock.ExpectExec("UPDATE vault_barrier .* WHERE id = 1 AND encrypted_barrier = \\$1").
		WithArgs([]byte("old"), []byte("new"), []byte("m")).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec("UPDATE vault_barrier").WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec("UPDATE vault_barrier").WillReturnError(errors.New("down"))
	mock.ExpectExec("UPDATE vault_barrier").WillReturnResult(sqlmock.NewErrorResult(errors.New("no count")))

	if ok, err := store.ReplaceBarrier([]byte("old"), []byte("new"), []byte("m")); err != nil || !ok {
		t.Fatalf("matching = %v, %v", ok, err)
	}
	if ok, err := store.ReplaceBarrier([]byte("stale"), []byte("new"), []byte("m")); err != nil || ok {
		t.Fatalf("stale = %v, %v", ok, err)
	}
	if _, err := store.ReplaceBarrier([]byte("o"), []byte("n"), []byte("m")); err == nil {
		t.Fatal("a database error must surface")
	}
	if _, err := store.ReplaceBarrier([]byte("o"), []byte("n"), []byte("m")); err == nil {
		t.Fatal("an unreadable row count must surface")
	}
}

func TestPostgresReplaceSecretIfWritesOnlyWhileTheEntryIsUnchanged(t *testing.T) {
	store, mock := mockStore(t)
	mock.ExpectExec("UPDATE vault_secrets SET entry = \\$3 WHERE path = \\$1 AND entry = \\$2").
		WithArgs("pki/signing/ring", []byte("old"), []byte("new")).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec("UPDATE vault_secrets").WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec("UPDATE vault_secrets").WillReturnError(errors.New("down"))
	mock.ExpectExec("UPDATE vault_secrets").WillReturnResult(sqlmock.NewErrorResult(errors.New("no count")))

	if won, err := store.ReplaceSecretIf("pki/signing/ring", []byte("old"), []byte("new")); err != nil || !won {
		t.Fatalf("unchanged = %v, %v", won, err)
	}
	if won, err := store.ReplaceSecretIf("pki/signing/ring", []byte("old"), []byte("new")); err != nil || won {
		t.Fatalf("changed = %v, %v", won, err)
	}
	if _, err := store.ReplaceSecretIf("p", nil, nil); err == nil {
		t.Fatal("a database error must surface")
	}
	if _, err := store.ReplaceSecretIf("p", nil, nil); err == nil {
		t.Fatal("an unreadable row count must surface")
	}
}

// A prefix is matched literally: % and _ in it must not widen a delete or a list (a LIKE pattern would let
// "%" delete every secret and "pki_signing_ring" delete the signing ring).
func TestPostgresPrefixIsMatchedLiterally(t *testing.T) {
	store, mock := mockStore(t)
	mock.ExpectExec("DELETE FROM vault_secrets WHERE starts_with\\(path, \\$1\\)").WithArgs("%").
		WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectQuery("SELECT path FROM vault_secrets WHERE starts_with\\(path, \\$1\\) ORDER BY path").WithArgs("pki_signing").
		WillReturnRows(sqlmock.NewRows([]string{"path"}))
	if _, err := store.DeletePrefix("%"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.ListSecrets("pki_signing"); err != nil {
		t.Fatal(err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}
