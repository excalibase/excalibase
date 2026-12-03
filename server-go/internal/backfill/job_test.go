package backfill

import "testing"

// A job loaded from the store has only its statement text; Restore must give
// the plan back its SET and WHERE, or every batch would be a syntax error.
func TestRestoreRebuildsThePlanFromTheStoredStatement(t *testing.T) {
	job := Job{Dialect: Postgres, Statement: "UPDATE orders SET total = 0 WHERE total IS NULL",
		Plan: Plan{Dialect: Postgres, Key: "id", BatchSize: 10, Statement: Statement{Schema: "public", Table: "orders"}}}
	if err := job.Restore(); err != nil {
		t.Fatal(err)
	}
	want := `UPDATE "public"."orders" SET total = 0 WHERE "id" > $1 AND "id" <= $2 AND (total IS NULL)`
	if got := job.Plan.UpdateSQL(true); got != want {
		t.Fatalf("got %s", got)
	}
	if err := job.Plan.Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestRestoreRefusesAStatementThatNoLongerParses(t *testing.T) {
	job := Job{Statement: "DELETE FROM orders"}
	if job.Restore() == nil {
		t.Fatal("a stored statement that is not an UPDATE must not run")
	}
}
