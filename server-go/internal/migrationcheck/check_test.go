package migrationcheck

import (
	"strings"
	"testing"
)

func codes(findings []Finding) []string {
	out := make([]string, len(findings))
	for index, finding := range findings {
		out[index] = finding.Code
	}
	return out
}

func TestPostgresFlagsStatementsThatLockOrBreak(t *testing.T) {
	cases := []struct {
		name     string
		sql      string
		wantCode string
		wantSafe string
	}{
		{"index without concurrently", "CREATE INDEX orders_idx ON orders (shipped_at)", CodeIndexLocksWrites,
			"CREATE INDEX CONCURRENTLY orders_idx ON orders (shipped_at)"},
		{"unique index", "create unique index orders_idx on orders (a)", CodeIndexLocksWrites,
			"create unique index CONCURRENTLY orders_idx on orders (a)"},
		{"check without not valid", "ALTER TABLE orders ADD CONSTRAINT c CHECK (a > 0)", CodeConstraintScansTable,
			"ALTER TABLE orders ADD CONSTRAINT c CHECK (a > 0) NOT VALID"},
		{"foreign key without not valid", "ALTER TABLE orders ADD CONSTRAINT fk FOREIGN KEY (c) REFERENCES customers (id)", CodeConstraintScansTable,
			"ALTER TABLE orders ADD CONSTRAINT fk FOREIGN KEY (c) REFERENCES customers (id) NOT VALID"},
		{"volatile default", "ALTER TABLE orders ADD COLUMN token uuid NOT NULL DEFAULT gen_random_uuid()", CodeColumnRewritesTable,
			"ALTER TABLE orders ADD COLUMN token uuid"},
		{"clock_timestamp default", "ALTER TABLE orders ADD COLUMN at timestamptz DEFAULT clock_timestamp()", CodeColumnRewritesTable,
			"ALTER TABLE orders ADD COLUMN at timestamptz"},
		{"identity column", "ALTER TABLE orders ADD COLUMN n int GENERATED ALWAYS AS IDENTITY", CodeColumnRewritesTable,
			"ALTER TABLE orders ADD COLUMN n int"},
		{"column type", "ALTER TABLE orders ALTER COLUMN total TYPE bigint", CodeTypeChangeRewrites, ""},
		{"set data type", "ALTER TABLE orders ALTER COLUMN total SET DATA TYPE numeric", CodeTypeChangeRewrites, ""},
		{"drop column", "ALTER TABLE orders DROP COLUMN old", CodeBreaking, ""},
		{"rename column", "ALTER TABLE orders RENAME COLUMN a TO b", CodeBreaking, ""},
		{"rename table", "ALTER TABLE orders RENAME TO sales", CodeBreaking, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			findings := Analyze(Postgres, tc.sql)
			if len(findings) != 1 || findings[0].Code != tc.wantCode {
				t.Fatalf("got %v, want [%s]", codes(findings), tc.wantCode)
			}
			if findings[0].SafeSQL != tc.wantSafe {
				t.Errorf("safe: got %q, want %q", findings[0].SafeSQL, tc.wantSafe)
			}
			if findings[0].Message == "" {
				t.Error("a finding says why")
			}
		})
	}
}

func TestPostgresLeavesSafeStatementsAlone(t *testing.T) {
	for _, sql := range []string{
		"CREATE INDEX CONCURRENTLY i ON t (a)",
		"ALTER TABLE t ADD CONSTRAINT c CHECK (a > 0) NOT VALID",
		"ALTER TABLE t ADD CONSTRAINT fk FOREIGN KEY (a) REFERENCES u (id) NOT VALID",
		"ALTER TABLE t VALIDATE CONSTRAINT c",
		"ALTER TABLE t ADD COLUMN a int",
		"ALTER TABLE t ADD COLUMN a int DEFAULT 0",
		"ALTER TABLE t ADD COLUMN created timestamptz NOT NULL DEFAULT now()",
		"ALTER TABLE t ADD CONSTRAINT pk PRIMARY KEY USING INDEX t_idx",
		"SELECT 'CREATE INDEX x ON t (a)'",
		"-- CREATE INDEX x ON t (a)\nSELECT 1",
		"INSERT INTO t VALUES ('DROP COLUMN')",
		"CREATE TABLE t (a int, CONSTRAINT c CHECK (a > 0))",
	} {
		if findings := Analyze(Postgres, sql); len(findings) != 0 {
			t.Errorf("%q: flagged %v", sql, codes(findings))
		}
	}
}

func TestPostgresReadsEveryStatementOfAScript(t *testing.T) {
	script := "SELECT 1; CREATE INDEX a ON t (x); ALTER TABLE t DROP COLUMN y; -- done"
	findings := Analyze(Postgres, script)
	if got := strings.Join(codes(findings), ","); got != CodeIndexLocksWrites+","+CodeBreaking {
		t.Fatalf("got %s", got)
	}
	if findings[0].Statement != 2 || findings[1].Statement != 3 {
		t.Errorf("statement numbers: %d %d", findings[0].Statement, findings[1].Statement)
	}
}

func TestPostgresIgnoresSemicolonsInQuotesAndDollarBodies(t *testing.T) {
	script := "CREATE FUNCTION f() RETURNS void AS $$ BEGIN CREATE INDEX x ON t (a); END $$ LANGUAGE plpgsql; SELECT 'a;b'"
	if findings := Analyze(Postgres, script); len(findings) != 0 {
		t.Errorf("flagged %v", codes(findings))
	}
}

func TestPostgresSafeSQLOfAScriptKeepsTheRest(t *testing.T) {
	findings := Analyze(Postgres, "CREATE INDEX a ON t (x); SELECT 1")
	if len(findings) != 1 || findings[0].SafeSQL != "CREATE INDEX CONCURRENTLY a ON t (x)" {
		t.Fatalf("got %+v", findings)
	}
}

func TestFollowUpsTellTheNextStep(t *testing.T) {
	check := Analyze(Postgres, "ALTER TABLE orders ADD CONSTRAINT c CHECK (a > 0)")[0]
	if check.FollowUp != "ALTER TABLE orders VALIDATE CONSTRAINT c" {
		t.Errorf("follow-up: %q", check.FollowUp)
	}
}

func TestIndexFindingNamesTheTransactionLimit(t *testing.T) {
	finding := Analyze(Postgres, "CREATE INDEX i ON t (a)")[0]
	if !finding.RunOutsideTransaction {
		t.Error("CONCURRENTLY cannot run in a transaction block, so the safe version runs outside one")
	}
}

func TestMySQLNamesTheAlgorithmAndLock(t *testing.T) {
	cases := []struct{ name, sql, wantSafe string }{
		{"add column", "ALTER TABLE orders ADD COLUMN note text", "ALTER TABLE orders ADD COLUMN note text, ALGORITHM=INSTANT"},
		{"add index", "ALTER TABLE orders ADD INDEX i (a)", "ALTER TABLE orders ADD INDEX i (a), ALGORITHM=INPLACE, LOCK=NONE"},
		{"create index", "CREATE INDEX i ON orders (a)", "CREATE INDEX i ON orders (a) ALGORITHM=INPLACE LOCK=NONE"},
		{"set default", "ALTER TABLE orders ALTER COLUMN total SET DEFAULT 0", "ALTER TABLE orders ALTER COLUMN total SET DEFAULT 0, ALGORITHM=INPLACE, LOCK=NONE"},
		{"two actions", "ALTER TABLE orders ADD COLUMN a int, ADD COLUMN b int", "ALTER TABLE orders ADD COLUMN a int, ADD COLUMN b int, ALGORITHM=INPLACE, LOCK=NONE"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			findings := Analyze(MySQL, tc.sql)
			if len(findings) != 1 || findings[0].Code != CodeMySQLNoAlgorithm || findings[0].SafeSQL != tc.wantSafe {
				t.Fatalf("got %+v, want safe %q", findings, tc.wantSafe)
			}
		})
	}
}

func TestMySQLLeavesAnAlterThatNamesItsAlgorithm(t *testing.T) {
	for _, sql := range []string{
		"ALTER TABLE t ADD COLUMN a int, ALGORITHM=INSTANT",
		"ALTER TABLE t ADD INDEX i (a), ALGORITHM=INPLACE, LOCK=NONE",
		"ALTER TABLE t ADD INDEX i (a), LOCK=NONE, ALGORITHM=INPLACE",
		"CREATE INDEX i ON t (a) ALGORITHM=INPLACE LOCK=NONE",
		"SELECT 'ALTER TABLE t ADD COLUMN a int'",
		"CREATE TABLE t (a int)",
	} {
		if findings := Analyze(MySQL, sql); len(findings) != 0 {
			t.Errorf("%q: flagged %v", sql, codes(findings))
		}
	}
}

func TestMySQLFlagsWhatNoOnlineAlgorithmCanDo(t *testing.T) {
	for _, tc := range []struct{ sql, code string }{
		{"ALTER TABLE t ADD COLUMN id int AUTO_INCREMENT, ADD KEY (id)", CodeMySQLBlocksWrites},
		{"ALTER TABLE t ADD FULLTEXT INDEX f (body)", CodeMySQLBlocksWrites},
		{"ALTER TABLE t DROP COLUMN a", CodeBreaking},
		{"ALTER TABLE t RENAME COLUMN a TO b", CodeBreaking},
		{"ALTER TABLE t CHANGE a b int", CodeBreaking},
	} {
		got := codes(Analyze(MySQL, tc.sql))
		if len(got) == 0 || got[0] != tc.code {
			t.Errorf("%q: got %v, want first %s", tc.sql, got, tc.code)
		}
	}
}

func TestSafeScriptReplacesOnlyTheFlaggedStatements(t *testing.T) {
	script := "SELECT 1;\nALTER TABLE t ADD CONSTRAINT c CHECK (x > 0);\nALTER TABLE t DROP COLUMN y;"
	want := "SELECT 1;\nALTER TABLE t ADD CONSTRAINT c CHECK (x > 0) NOT VALID;\nALTER TABLE t DROP COLUMN y;"
	if got := SafeScript(script, Analyze(Postgres, script)); got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestSafeScriptIsEmptyWhenNothingHasASafeVersion(t *testing.T) {
	script := "ALTER TABLE t DROP COLUMN y"
	if got := SafeScript(script, Analyze(Postgres, script)); got != "" {
		t.Errorf("got %q", got)
	}
}

func TestFlaggedStatementWithoutASafeRewrite(t *testing.T) {
	for _, sql := range []string{
		"ALTER TABLE t ADD CONSTRAINT c CHECK (a > 0), ADD COLUMN b int",
		"ALTER TABLE t ADD COLUMN id serial",
		"ALTER TABLE t ADD COLUMN u uuid DEFAULT gen_random_uuid(), ADD COLUMN b int",
	} {
		findings := Analyze(Postgres, sql)
		if len(findings) == 0 || findings[0].SafeSQL != "" {
			t.Errorf("%q: got %+v", sql, findings)
		}
	}
}

func TestPostgresReadsQuotedNamesAndLeadingComments(t *testing.T) {
	findings := Analyze(Postgres, "-- add it\nALTER TABLE \"My Orders\" ADD CONSTRAINT \"c 1\" CHECK (a > 0)")
	if len(findings) != 1 || findings[0].FollowUp != `ALTER TABLE "My Orders" VALIDATE CONSTRAINT "c 1"` {
		t.Fatalf("got %+v", findings)
	}
	if findings[0].SafeSQL != "-- add it\nALTER TABLE \"My Orders\" ADD CONSTRAINT \"c 1\" CHECK (a > 0) NOT VALID" {
		t.Errorf("safe: %q", findings[0].SafeSQL)
	}
}

func TestRenamingAConstraintIsNotBreaking(t *testing.T) {
	if findings := Analyze(Postgres, "ALTER TABLE t RENAME CONSTRAINT a TO b"); len(findings) != 0 {
		t.Errorf("flagged %v", codes(findings))
	}
}

func TestSafeScriptKeepsLeadingSpace(t *testing.T) {
	script := "SELECT 1;\n\n  ALTER TABLE t ADD CONSTRAINT c CHECK (x > 0)"
	want := "SELECT 1;\n\n  ALTER TABLE t ADD CONSTRAINT c CHECK (x > 0) NOT VALID"
	if got := SafeScript(script, Analyze(Postgres, script)); got != want {
		t.Errorf("got %q", got)
	}
}
