package tableimport

import (
	"errors"
	"strings"
	"testing"

	"github.com/lib/pq"
)

// The caller reads the database's own message about their own row. What is kept with the import's record says the
// line, the column and the kind of fault, never what the cell held (EXC-1179).
func TestARefusedRowNeverQuotesTheCell(t *testing.T) {
	const cell = "4111-1111-secret"
	cases := []struct {
		pqErr        pq.Error
		column, want string
	}{
		{pq.Error{Code: "22007", Message: `invalid input syntax for type date: "` + cell + `"`, Where: `COPY imp, line 2, column d: "` + cell + `"`}, "d", "not a valid date or time"},
		{pq.Error{Code: "22P02", Message: `invalid input syntax for type integer: "` + cell + `"`, Where: `COPY imp, line 2, column qty: "` + cell + `"`}, "qty", "not a valid value"},
		{pq.Error{Code: "22001", Message: "value too long for type character varying(3)", Where: `COPY imp, line 2, column code: "` + cell + `"`}, "code", "longer than the column allows"},
		{pq.Error{Code: "22003", Message: `value "` + cell + `" is out of range`, Where: "COPY imp, line 2"}, "", "out of range"},
		{pq.Error{Code: "23505", Message: `duplicate key value violates unique constraint "imp_pkey"`, Constraint: "imp_pkey", Detail: "Key (id)=(" + cell + ") already exists.", Where: "COPY imp, line 2"}, "", "same unique value already exists (imp_pkey)"},
		{pq.Error{Code: "23502", Message: `null value in column "name" violates not-null constraint`, Column: "name", Where: `COPY imp, line 2: "` + cell + `"`}, "name", "needs a value"},
		{pq.Error{Code: "23503", Constraint: "imp_owner_fkey", Message: cell, Where: "COPY imp, line 2"}, "", "row that does not exist (imp_owner_fkey)"},
		{pq.Error{Code: "23514", Constraint: "imp_check", Message: cell, Where: "COPY imp, line 2"}, "", "check rule (imp_check)"},
		{pq.Error{Code: "22999", Message: cell, Where: "COPY imp, line 2"}, "", "does not fit the column"},
		{pq.Error{Code: "23001", Message: cell, Where: "COPY imp, line 2"}, "", "breaks a rule"},
	}
	for _, tc := range cases {
		var rowErrs *RowErrors
		if !errors.As(classify(&tc.pqErr, []int{10, 11}), &rowErrs) {
			t.Fatalf("%s: not a row error", tc.pqErr.Code)
		}
		if now := rowErrs.Errors[0]; now.Line != 11 || now.Message != tc.pqErr.Message {
			t.Errorf("%s: the caller reads %+v", tc.pqErr.Code, now)
		}
		var kept *RowErrors
		if !errors.As(Storable(rowErrs), &kept) {
			t.Fatalf("%s: nothing to keep", tc.pqErr.Code)
		}
		got := kept.Errors[0]
		if got.Line != 11 || got.Column != tc.column || !strings.Contains(got.Message, tc.want) || got.Value != "" {
			t.Errorf("%s: %+v, want column %q and %q", tc.pqErr.Code, got, tc.column, tc.want)
		}
		if strings.Contains(kept.Error(), cell) {
			t.Errorf("%s: the sentence quotes the cell: %s", tc.pqErr.Code, kept.Error())
		}
	}
}

// A customer's trigger writes the message, and can write the rule and column names too.
func TestWhatATriggerSaysIsNotKept(t *testing.T) {
	const cell = "4111-secret"
	where := "PL/pgSQL function check_row() line 3 at RAISE\nCOPY imp, line 2"
	for _, pqErr := range []pq.Error{
		{Code: "42501", Message: "not allowed: " + cell, Where: where},
		{Code: "23514", Message: cell, Constraint: cell, Column: cell, Where: where},
	} {
		refusal := classify(&pqErr, []int{10, 11})
		if !strings.Contains(refusal.Error(), cell) {
			t.Errorf("%s: the caller reads %s", pqErr.Code, refusal)
		}
		kept := Storable(refusal)
		var rowErrs *RowErrors
		if strings.Contains(kept.Error(), cell) || (errors.As(kept, &rowErrs) && rowErrs.Errors[0].Column != "") {
			t.Errorf("%s: kept %s", pqErr.Code, kept)
		}
	}
}
