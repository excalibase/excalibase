package backfill

import (
	"errors"
	"fmt"
	"testing"

	"github.com/go-sql-driver/mysql"
	"github.com/lib/pq"
)

func TestRefineKeepsTheDatabasesWordsAndHidesTheRest(t *testing.T) {
	target := SQLTarget{}
	pgErr := fmt.Errorf("exec: %w", &pq.Error{Code: "42703", Message: `column "x" does not exist`})
	if got := target.refine(pgErr); got.Error() != `column "x" does not exist` {
		t.Errorf("got %q", got)
	}
	netErr := errors.New("dial tcp 10.0.3.7:5432: connect: connection refused")
	if got := target.refine(netErr); got.Error() != unreachable {
		t.Errorf("connection detail leaked: %q", got)
	}
}

func TestRefineStillRecognisesALockTimeout(t *testing.T) {
	target := SQLTarget{}
	for _, cause := range []error{&pq.Error{Code: "55P03", Message: "canceling statement due to lock timeout"}, &mysql.MySQLError{Number: 1205, Message: "Lock wait timeout exceeded"}} {
		if !target.IsLockTimeout(target.refine(cause)) {
			t.Errorf("%v lost its lock timeout", cause)
		}
	}
	if target.IsLockTimeout(target.refine(errors.New("boom"))) {
		t.Error("an unknown error is not a lock timeout")
	}
}

func TestWithoutQuotingModes(t *testing.T) {
	got := withoutQuotingModes("ONLY_FULL_GROUP_BY,ANSI_QUOTES,NO_BACKSLASH_ESCAPES, STRICT_TRANS_TABLES")
	if got != "ONLY_FULL_GROUP_BY,STRICT_TRANS_TABLES" {
		t.Fatalf("got %q", got)
	}
}

func TestRefineHidesAuthAndConnectionErrorsFromTheDatabase(t *testing.T) {
	target := SQLTarget{}
	for _, cause := range []error{
		&pq.Error{Code: "28P01", Message: `password authentication failed for user "app"`},
		&pq.Error{Code: "08006", Message: "connection failure to 10.0.3.7"},
		&mysql.MySQLError{Number: 1045, Message: "Access denied for user 'u'@'10.0.3.7'"},
		&mysql.MySQLError{Number: 1130, Message: "Host '10.0.3.7' is not allowed to connect"},
	} {
		if got := target.refine(cause); got.Error() != unreachable {
			t.Errorf("%v leaked: %q", cause, got)
		}
	}
}
