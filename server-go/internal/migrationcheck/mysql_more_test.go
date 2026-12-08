package migrationcheck

import "testing"

// EXC-971. Every claim below is from the MySQL 8.4 Reference Manual, section 17.12.1 "Online DDL Operations"
// (https://dev.mysql.com/doc/refman/8.4/en/innodb-online-ddl-operations.html):
//   - "Column Operations", "Changing the column data type": only ALGORITHM=COPY, no concurrent DML. "Extending VARCHAR column
//     size" is in place only while the length bytes stay the same (0-255 bytes, or 256 and up).
//   - "Primary Key Operations" (Table 17.16): adding a primary key is in place and permits concurrent DML but rebuilds the
//     table; dropping a primary key alone is a copy that permits no concurrent DML; dropping one and adding another in
//     the same ALTER is in place with concurrent DML.
//   - "Table Operations": CONVERT TO CHARACTER SET is in place, rebuilds the table when the encoding differs,
//     and permits no concurrent DML. OPTIMIZE TABLE rebuilds the table in place with concurrent DML, but ALGORITHM and
//     LOCK syntax is not permitted on it and it is not in place for FULLTEXT tables.
//   - "Foreign Key Operations" (Table 17.19): adding a foreign key is in place only when foreign_key_checks is disabled;
//     otherwise only the COPY algorithm is supported.
func TestMySQLMoreRulesFlagWhatOnlyACopyCanDo(t *testing.T) {
	cases := []struct{ name, sql, wantCode, wantSafe string }{
		{"modify type", "ALTER TABLE orders MODIFY COLUMN total BIGINT", CodeMySQLTypeChangeCopies,
			"ALTER TABLE orders MODIFY COLUMN total BIGINT, ALGORITHM=INPLACE, LOCK=NONE"},
		{"change in place", "ALTER TABLE orders CHANGE total total BIGINT", CodeMySQLTypeChangeCopies,
			"ALTER TABLE orders CHANGE total total BIGINT, ALGORITHM=INPLACE, LOCK=NONE"},
		{"change quoted", "ALTER TABLE orders CHANGE COLUMN `total` `total` BIGINT", CodeMySQLTypeChangeCopies,
			"ALTER TABLE orders CHANGE COLUMN `total` `total` BIGINT, ALGORITHM=INPLACE, LOCK=NONE"},
		{"modify with a copy chosen", "ALTER TABLE orders MODIFY total BIGINT, ALGORITHM=COPY", CodeMySQLTypeChangeCopies, ""},
		{"add primary key", "ALTER TABLE orders ADD PRIMARY KEY (id)", CodeMySQLPrimaryKeyRebuild,
			"ALTER TABLE orders ADD PRIMARY KEY (id), ALGORITHM=INPLACE, LOCK=NONE"},
		{"add primary key, copy chosen", "ALTER TABLE orders ADD PRIMARY KEY (id), ALGORITHM=COPY", CodeMySQLPrimaryKeyRebuild, ""},
		{"drop primary key", "ALTER TABLE orders DROP PRIMARY KEY", CodeMySQLPrimaryKeyRebuild, ""},
		{"drop primary key, copy chosen", "ALTER TABLE orders DROP PRIMARY KEY, ALGORITHM=COPY", CodeMySQLPrimaryKeyRebuild, ""},
		{"replace primary key", "ALTER TABLE orders DROP PRIMARY KEY, ADD PRIMARY KEY (a, b)", CodeMySQLPrimaryKeyRebuild,
			"ALTER TABLE orders DROP PRIMARY KEY, ADD PRIMARY KEY (a, b), ALGORITHM=INPLACE, LOCK=NONE"},
		{"convert charset", "ALTER TABLE orders CONVERT TO CHARACTER SET utf8mb4", CodeMySQLCharsetConvert, ""},
		{"convert charset with a shared lock", "ALTER TABLE orders CONVERT TO CHARACTER SET utf8mb4, ALGORITHM=INPLACE, LOCK=SHARED", CodeMySQLCharsetConvert, ""},
		{"optimize", "OPTIMIZE TABLE orders", CodeMySQLRebuildsTable, ""},
		{"optimize local, two tables", "optimize local table a, b", CodeMySQLRebuildsTable, ""},
		{"foreign key", "ALTER TABLE orders ADD CONSTRAINT fk FOREIGN KEY (c) REFERENCES customers (id)", CodeMySQLForeignKeyCopies, ""},
		{"unnamed foreign key", "ALTER TABLE orders ADD FOREIGN KEY (c) REFERENCES customers (id)", CodeMySQLForeignKeyCopies, ""},
		{"foreign key, copy chosen", "ALTER TABLE orders ADD FOREIGN KEY (c) REFERENCES customers (id), ALGORITHM=COPY", CodeMySQLForeignKeyCopies, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			findings := Analyze(MySQL, tc.sql)
			if len(findings) != 1 || findings[0].Code != tc.wantCode {
				t.Fatalf("got %v, want [%s]", codes(findings), tc.wantCode)
			}
			if findings[0].SafeSQL != tc.wantSafe {
				t.Errorf("safe: got %q, want %q", findings[0].SafeSQL, tc.wantSafe)
			}
			if findings[0].Message == "" || findings[0].Severity != SeverityLock {
				t.Errorf("a finding says why, as a lock: %+v", findings[0])
			}
		})
	}
}

func TestMySQLMoreRulesLeaveTheSafeFormsClean(t *testing.T) {
	for _, sql := range []string{
		"ALTER TABLE orders MODIFY COLUMN total BIGINT, ALGORITHM=INPLACE, LOCK=NONE",
		"ALTER TABLE orders MODIFY COLUMN note VARCHAR(200), ALGORITHM=INPLACE, LOCK=NONE",
		"ALTER TABLE orders CHANGE total total BIGINT, LOCK=NONE, ALGORITHM=INPLACE",
		"ALTER TABLE orders ADD PRIMARY KEY (id), ALGORITHM=INPLACE, LOCK=NONE",
		"ALTER TABLE orders DROP PRIMARY KEY, ADD PRIMARY KEY (a), ALGORITHM=INPLACE, LOCK=NONE",
		"ALTER TABLE orders CONVERT TO CHARACTER SET utf8mb4, ALGORITHM=INPLACE, LOCK=NONE",
		"ALTER TABLE orders ADD FOREIGN KEY (c) REFERENCES customers (id), ALGORITHM=INPLACE, LOCK=NONE",
		"ALTER TABLE orders DROP FOREIGN KEY fk, ALGORITHM=INPLACE, LOCK=NONE",
		"SET foreign_key_checks = 0;\nALTER TABLE orders ADD FOREIGN KEY (c) REFERENCES customers (id), ALGORITHM=INPLACE, LOCK=NONE;\nSET foreign_key_checks = 1",
		"ANALYZE TABLE orders",
		"SELECT 'OPTIMIZE TABLE t; ALTER TABLE t DROP PRIMARY KEY'",
		"-- OPTIMIZE TABLE orders\nSELECT 1",
	} {
		if findings := Analyze(MySQL, sql); len(findings) != 0 {
			t.Errorf("%q flagged %v", sql, codes(findings))
		}
	}
}

// Turning foreign_key_checks off skips checking the old rows, so it is the caller's choice, and it only
// covers statements after it: back on, the next foreign key is a copy again.
func TestForeignKeyChecksOffCoversOnlyTheStatementsUntilItIsTurnedBackOn(t *testing.T) {
	script := "SET foreign_key_checks=0; ALTER TABLE a ADD FOREIGN KEY (x) REFERENCES b (id), ALGORITHM=INPLACE;" +
		" SET SESSION foreign_key_checks=ON; ALTER TABLE c ADD FOREIGN KEY (x) REFERENCES b (id)"
	findings := Analyze(MySQL, script)
	if len(findings) != 1 || findings[0].Code != CodeMySQLForeignKeyCopies || findings[0].Statement != 4 {
		t.Fatalf("got %+v", findings)
	}
}

func TestMySQLKeepsABreakingChangeBreaking(t *testing.T) {
	for _, sql := range []string{
		"ALTER TABLE t CHANGE a b int",
		"ALTER TABLE t DROP COLUMN a, MODIFY b BIGINT",
		"ALTER TABLE t RENAME COLUMN a TO b",
	} {
		if got := codes(Analyze(MySQL, sql)); len(got) != 1 || got[0] != CodeBreaking {
			t.Errorf("%q: got %v", sql, got)
		}
	}
}

// With the checks off the foreign key is no copy, so only the generic advice to name the algorithm remains.
func TestForeignKeyChecksOffInAnySpellingEndsTheCopyWarning(t *testing.T) {
	for _, off := range []string{"0", "OFF", "off", "false", "FALSE"} {
		script := "SET foreign_key_checks = " + off + "; ALTER TABLE a ADD FOREIGN KEY (x) REFERENCES b (id)"
		findings := Analyze(MySQL, script)
		if len(findings) != 1 || findings[0].Code != CodeMySQLNoAlgorithm || findings[0].Statement != 2 {
			t.Errorf("%s: got %+v", off, findings)
		}
	}
}
