package credgen

import (
	"context"
	"database/sql"
	"errors"
	"regexp"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
)

func holdTx(t *testing.T) (*sql.Tx, sqlmock.Sqlmock) {
	t.Helper()
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	mock.ExpectBegin()
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	return tx, mock
}

func held() *sqlmock.Rows { return sqlmock.NewRows([]string{"held"}).AddRow(1) }

func TestHoldAtRefusesAGenerationThatMoved(t *testing.T) {
	tx, mock := holdTx(t)
	mock.ExpectQuery(regexp.QuoteMeta(holdSQL)).WithArgs("u1", int64(3)).WillReturnError(sql.ErrNoRows)
	if err := HoldAt(context.Background(), tx, "u1", 3); !errors.Is(err, ErrStale) {
		t.Fatalf("got %v, want ErrStale", err)
	}
	mock.ExpectQuery(regexp.QuoteMeta(holdSQL)).WithArgs("u1", int64(4)).WillReturnRows(held())
	if err := HoldAt(context.Background(), tx, "u1", 4); err != nil {
		t.Fatalf("a current generation: %v", err)
	}
}

func TestHoldAtReportsADatabaseErrorAsAnError(t *testing.T) {
	tx, mock := holdTx(t)
	mock.ExpectQuery(regexp.QuoteMeta(holdSQL)).WillReturnError(errors.New("conn reset"))
	if err := HoldAt(context.Background(), tx, "u1", 1); err == nil || errors.Is(err, ErrStale) {
		t.Fatalf("got %v, want a plain error", err)
	}
}

func TestHoldRefusesAnUnstampedMaker(t *testing.T) {
	tx, _ := holdTx(t)
	if err := Hold(context.Background(), tx, "u1"); !errors.Is(err, ErrUnstamped) {
		t.Fatalf("got %v, want ErrUnstamped", err)
	}
}

func TestHoldTakesTheSignInTokenAMakerCarried(t *testing.T) {
	tx, mock := holdTx(t)
	ctx := WithMadeByToken(With(context.Background(), "sa", 2), "mover", "hash-t")
	mock.ExpectQuery(regexp.QuoteMeta(holdSQL)).WithArgs("sa", int64(2)).WillReturnRows(held())
	mock.ExpectQuery(regexp.QuoteMeta(holdSignInSQL)).WithArgs("hash-t").WillReturnError(sql.ErrNoRows)
	if err := Hold(ctx, tx, "sa"); !errors.Is(err, ErrStale) {
		t.Fatalf("a deleted sign-in token: got %v, want ErrStale", err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestHoldThroughAServiceKeyHoldsTheKey(t *testing.T) {
	tx, mock := holdTx(t)
	ctx := WithServiceKey(context.Background(), "service-account:sa", "k1")
	mock.ExpectQuery(regexp.QuoteMeta(holdKeySQL)).WithArgs("k1").WillReturnRows(held())
	if err := Hold(ctx, tx, "service-account:sa"); err != nil {
		t.Fatal(err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestUncheckedSkipsEveryHold(t *testing.T) {
	tx, mock := holdTx(t)
	ctx := Unchecked(WithReplaced(WithMadeByToken(context.Background(), "mover", "hash-t"), "hash-old"))
	mock.ExpectQuery(regexp.QuoteMeta(lockMakerSQL)).WithArgs("u1").WillReturnError(sql.ErrNoRows)
	if err := Hold(ctx, tx, "u1"); err != nil {
		t.Fatal(err)
	}
	if err := HoldSignIn(ctx, tx); err != nil {
		t.Fatal(err)
	}
	if err := HoldReplaced(ctx, tx); err != nil {
		t.Fatal(err)
	}
	if err := HoldCallers(ctx, tx, "u1"); err != nil {
		t.Fatal(err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestHoldReplacedRefusesATokenTheUndoDeleted(t *testing.T) {
	tx, mock := holdTx(t)
	if err := HoldReplaced(context.Background(), tx); err != nil {
		t.Fatalf("no replaced token holds nothing: %v", err)
	}
	ctx := WithReplaced(context.Background(), "hash-old")
	mock.ExpectQuery(regexp.QuoteMeta(holdSignInSQL)).WithArgs("hash-old").WillReturnError(sql.ErrNoRows)
	if err := HoldReplaced(ctx, tx); !errors.Is(err, ErrStale) {
		t.Fatalf("got %v, want ErrStale", err)
	}
}

func TestHoldMakersHoldsTheOwnerThenEachOtherStampOnce(t *testing.T) {
	tx, mock := holdTx(t)
	ctx := With(With(With(context.Background(), "admin", 7), "sa", 1), "admin", 7)
	ctx = WithServiceKey(ctx, "service-account:x", "k9")
	mock.ExpectQuery(regexp.QuoteMeta(holdSQL)).WithArgs("sa", int64(1)).WillReturnRows(held())
	mock.ExpectQuery(regexp.QuoteMeta(holdKeySQL)).WithArgs("k9").WillReturnRows(held())
	mock.ExpectQuery(regexp.QuoteMeta(holdSQL)).WithArgs("admin", int64(7)).WillReturnRows(held())
	if err := HoldMakers(ctx, tx, "sa"); err != nil {
		t.Fatal(err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestHoldCallersStopsAtAStaleCaller(t *testing.T) {
	tx, mock := holdTx(t)
	ctx := With(context.Background(), "admin", 7)
	mock.ExpectQuery(regexp.QuoteMeta(holdSQL)).WithArgs("admin", int64(7)).WillReturnError(sql.ErrNoRows)
	if err := HoldCallers(ctx, tx, "sa"); !errors.Is(err, ErrStale) {
		t.Fatalf("got %v, want ErrStale", err)
	}
}

func TestTakeTurnReportsAFailure(t *testing.T) {
	tx, mock := holdTx(t)
	mock.ExpectExec(regexp.QuoteMeta(turnSQL)).WithArgs("u1").WillReturnResult(sqlmock.NewResult(0, 1))
	if err := TakeTurn(context.Background(), tx, "u1"); err != nil {
		t.Fatal(err)
	}
	mock.ExpectExec(regexp.QuoteMeta(turnSQL)).WillReturnError(errors.New("conn reset"))
	if err := TakeTurn(context.Background(), tx, "u1"); err == nil {
		t.Fatal("a lost connection is a failure")
	}
}
