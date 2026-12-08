package migrationcheck

import "testing"

const dropColumnQ = "ALTER TABLE z DROP COLUMN q"

// A trailing comment must not swallow the suffix the safe version adds.
func TestSafeVersionGoesBeforeATrailingComment(t *testing.T) {
	cases := []struct {
		name     string
		engine   Engine
		sql      string
		wantSafe string
	}{
		{"pg not valid, line comment", Postgres, "ALTER TABLE t ADD CONSTRAINT c CHECK (x > 0) -- keep",
			"ALTER TABLE t ADD CONSTRAINT c CHECK (x > 0) NOT VALID -- keep"},
		{"pg not valid, block comment", Postgres, "ALTER TABLE t ADD CONSTRAINT c CHECK (x > 0) /* keep */",
			"ALTER TABLE t ADD CONSTRAINT c CHECK (x > 0) NOT VALID /* keep */"},
		{"pg not valid, comment on its own line", Postgres, "ALTER TABLE t ADD CONSTRAINT c CHECK (x > 0)\n-- keep\n",
			"ALTER TABLE t ADD CONSTRAINT c CHECK (x > 0) NOT VALID\n-- keep"},
		{"mysql instant, line comment", MySQL, "ALTER TABLE t ADD COLUMN c int -- note",
			"ALTER TABLE t ADD COLUMN c int, ALGORITHM=INSTANT -- note"},
		{"mysql instant, hash comment", MySQL, "ALTER TABLE t ADD COLUMN c int # note",
			"ALTER TABLE t ADD COLUMN c int, ALGORITHM=INSTANT # note"},
		{"mysql instant, string default", MySQL, "ALTER TABLE t ADD COLUMN c varchar(5) DEFAULT 'x'",
			"ALTER TABLE t ADD COLUMN c varchar(5) DEFAULT 'x', ALGORITHM=INSTANT"},
		{"mysql instant, string comment", MySQL, "ALTER TABLE t ADD COLUMN c varchar(5) COMMENT 'hi'",
			"ALTER TABLE t ADD COLUMN c varchar(5) COMMENT 'hi', ALGORITHM=INSTANT"},
		{"mysql instant, string then comment", MySQL, "ALTER TABLE t ADD COLUMN c varchar(5) DEFAULT 'x' -- n",
			"ALTER TABLE t ADD COLUMN c varchar(5) DEFAULT 'x', ALGORITHM=INSTANT -- n"},
		{"mysql inplace, block comment", MySQL, "ALTER TABLE t ADD INDEX i (a) /* note */",
			"ALTER TABLE t ADD INDEX i (a), ALGORITHM=INPLACE, LOCK=NONE /* note */"},
		{"mysql create index, line comment", MySQL, "CREATE INDEX i ON t (a) -- note",
			"CREATE INDEX i ON t (a) ALGORITHM=INPLACE LOCK=NONE -- note"},
		{"mysql create index, block comment", MySQL, "CREATE INDEX i ON t (a) /* note */",
			"CREATE INDEX i ON t (a) ALGORITHM=INPLACE LOCK=NONE /* note */"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			findings := Analyze(tc.engine, tc.sql)
			if len(findings) != 1 || findings[0].SafeSQL != tc.wantSafe {
				t.Fatalf("got %+v, want safe %q", findings, tc.wantSafe)
			}
		})
	}
}

// CONCURRENTLY cannot run inside the implicit transaction a multi-statement
// script runs in, so such a script gets no safe version; the statement does.
func TestNoSafeScriptWhenAConcurrentBuildSharesTheScript(t *testing.T) {
	script := "CREATE INDEX i ON t (a);\nCREATE TABLE u (id int);"
	findings := Analyze(Postgres, script)
	if len(findings) != 1 || !findings[0].RunOutsideTransaction || findings[0].SafeSQL == "" {
		t.Fatalf("got %+v", findings)
	}
	if got := SafeScript(script, findings); got != "" {
		t.Errorf("safe script: %q", got)
	}
}

func TestASingleConcurrentBuildKeepsItsSafeScript(t *testing.T) {
	script := "CREATE INDEX i ON t (a);"
	if got := SafeScript(script, Analyze(Postgres, script)); got != "CREATE INDEX CONCURRENTLY i ON t (a);" {
		t.Errorf("safe script: %q", got)
	}
}

func TestADollarInsideANameOpensNoDollarQuote(t *testing.T) {
	script := "ALTER TABLE foo$bar$ ADD COLUMN x int; SELECT 1; " + dropColumnQ
	findings := Analyze(Postgres, script)
	if len(findings) != 1 || findings[0].Code != CodeBreaking || findings[0].Statement != 3 {
		t.Fatalf("got %+v", findings)
	}
}

func TestPostgresEscapeStringsKeepTheirBackslashQuote(t *testing.T) {
	script := `INSERT INTO t VALUES (E'it\'s'); ` + dropColumnQ
	findings := Analyze(Postgres, script)
	if len(findings) != 1 || findings[0].Code != CodeBreaking || findings[0].Statement != 2 {
		t.Fatalf("got %+v", findings)
	}
	if findings := Analyze(Postgres, `SELECT E'a\' DROP COLUMN b'`); len(findings) != 0 {
		t.Errorf("an E-string's text was read: %v", codes(findings))
	}
}

func TestAPlainPostgresStringKeepsItsBackslash(t *testing.T) {
	script := `INSERT INTO t VALUES ('C:\'); ` + dropColumnQ
	if findings := Analyze(Postgres, script); len(findings) != 1 || findings[0].Statement != 2 {
		t.Fatalf("got %+v", findings)
	}
}

func TestDroppingATableBreaks(t *testing.T) {
	for _, tc := range []struct {
		engine Engine
		sql    string
	}{
		{Postgres, "DROP TABLE users"},
		{Postgres, "drop table if exists users cascade"},
		{MySQL, "DROP TABLE users"},
	} {
		findings := Analyze(tc.engine, tc.sql)
		if len(findings) != 1 || findings[0].Code != CodeBreaking {
			t.Errorf("%s %q: got %v", tc.engine, tc.sql, codes(findings))
		}
	}
	// Dropping an index is a lock, not a break (EXC-970).
	if findings := Analyze(Postgres, "DROP INDEX i"); len(findings) != 1 || findings[0].Code != CodeDropIndexBlocks {
		t.Errorf("drop index flagged %v", codes(findings))
	}
}

func TestSetNotNullScansUnderAnExclusiveLock(t *testing.T) {
	findings := Analyze(Postgres, "ALTER TABLE orders ALTER COLUMN total SET NOT NULL")
	if len(findings) != 1 || findings[0].Code != CodeNotNullScansTable || findings[0].Severity != SeverityLock {
		t.Fatalf("got %+v", findings)
	}
	finding := findings[0]
	if finding.SafeSQL != "ALTER TABLE orders ADD CONSTRAINT total_not_null CHECK (total IS NOT NULL) NOT VALID" {
		t.Errorf("safe: %q", finding.SafeSQL)
	}
	wantFollowUp := "ALTER TABLE orders VALIDATE CONSTRAINT total_not_null; " +
		"ALTER TABLE orders ALTER COLUMN total SET NOT NULL; ALTER TABLE orders DROP CONSTRAINT total_not_null"
	if finding.FollowUp != wantFollowUp {
		t.Errorf("follow-up: %q", finding.FollowUp)
	}
}

func TestSetNotNullWithoutASafeRewrite(t *testing.T) {
	for _, sql := range []string{
		`ALTER TABLE orders ALTER COLUMN "Total" SET NOT NULL`,
		"ALTER TABLE orders ALTER COLUMN a SET NOT NULL, ALTER COLUMN b SET NOT NULL",
	} {
		findings := Analyze(Postgres, sql)
		if len(findings) != 1 || findings[0].Code != CodeNotNullScansTable || findings[0].SafeSQL != "" {
			t.Errorf("%q: got %+v", sql, findings)
		}
	}
	if findings := Analyze(Postgres, "ALTER TABLE orders ALTER COLUMN total DROP NOT NULL"); len(findings) != 0 {
		t.Errorf("drop not null flagged %v", codes(findings))
	}
}
