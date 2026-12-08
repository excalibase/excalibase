package migrationcheck

import (
	"testing"
)

// EXC-970: the second wave of Postgres rules, each with its safe form passing clean.
func TestPostgresMoreRulesFlagAndOfferTheSafeVersion(t *testing.T) {
	cases := []struct {
		name, sql, wantCode, wantSafe, wantFollow string
		outside                                   bool
	}{
		{"named unique", "ALTER TABLE orders ADD CONSTRAINT orders_ref_key UNIQUE (ref)", CodeUniqueBuildsIndex,
			"CREATE UNIQUE INDEX CONCURRENTLY orders_ref_key ON orders (ref)",
			"ALTER TABLE orders ADD CONSTRAINT orders_ref_key UNIQUE USING INDEX orders_ref_key", true},
		{"unnamed unique", "ALTER TABLE orders ADD UNIQUE (ref)", CodeUniqueBuildsIndex,
			"CREATE UNIQUE INDEX CONCURRENTLY orders_ref_key ON orders (ref)",
			"ALTER TABLE orders ADD CONSTRAINT orders_ref_key UNIQUE USING INDEX orders_ref_key", true},
		{"unnamed composite unique", "ALTER TABLE orders ADD UNIQUE (a, b)", CodeUniqueBuildsIndex,
			"CREATE UNIQUE INDEX CONCURRENTLY orders_a_b_key ON orders (a, b)",
			"ALTER TABLE orders ADD CONSTRAINT orders_a_b_key UNIQUE USING INDEX orders_a_b_key", true},
		{"named primary key", "ALTER TABLE orders ADD CONSTRAINT orders_pk PRIMARY KEY (id)", CodeUniqueBuildsIndex,
			"CREATE UNIQUE INDEX CONCURRENTLY orders_pk ON orders (id)",
			"ALTER TABLE orders ADD CONSTRAINT orders_pk PRIMARY KEY USING INDEX orders_pk", true},
		{"unnamed primary key", "alter table orders add primary key (id)", CodeUniqueBuildsIndex,
			"CREATE UNIQUE INDEX CONCURRENTLY orders_pkey ON orders (id)",
			"ALTER TABLE orders ADD CONSTRAINT orders_pkey PRIMARY KEY USING INDEX orders_pkey", true},
		{"unique with a schema-qualified table and no name", "ALTER TABLE app.orders ADD UNIQUE (ref)", CodeUniqueBuildsIndex, "", "", false},
		{"unique deferrable", "ALTER TABLE orders ADD CONSTRAINT u UNIQUE (ref) DEFERRABLE", CodeUniqueBuildsIndex, "", "", false},
		{"unique beside another action", "ALTER TABLE orders ADD UNIQUE (ref), ADD COLUMN b int", CodeUniqueBuildsIndex, "", "", false},
		{"drop index", "DROP INDEX orders_idx", CodeDropIndexBlocks, "DROP INDEX CONCURRENTLY orders_idx", "", true},
		{"drop index if exists", "DROP INDEX IF EXISTS orders_idx", CodeDropIndexBlocks, "DROP INDEX CONCURRENTLY IF EXISTS orders_idx", "", true},
		{"drop several indexes", "DROP INDEX a, b", CodeDropIndexBlocks, "", "", false},
		{"drop index cascade", "DROP INDEX a CASCADE", CodeDropIndexBlocks, "", "", false},
		{"reindex index", "REINDEX INDEX orders_idx", CodeRewriteMaintenance, "REINDEX INDEX CONCURRENTLY orders_idx", "", true},
		{"reindex table", "reindex table orders", CodeRewriteMaintenance, "reindex table CONCURRENTLY orders", "", true},
		{"reindex with options", "REINDEX (VERBOSE) TABLE orders", CodeRewriteMaintenance, "REINDEX (VERBOSE) TABLE CONCURRENTLY orders", "", true},
		{"reindex system", "REINDEX SYSTEM app", CodeRewriteMaintenance, "", "", false},
		{"vacuum full", "VACUUM FULL orders", CodeRewriteMaintenance, "", "", false},
		{"vacuum full option", "VACUUM (FULL, ANALYZE) orders", CodeRewriteMaintenance, "", "", false},
		{"vacuum full true", "VACUUM (FULL true) orders", CodeRewriteMaintenance, "", "", false},
		{"cluster", "CLUSTER orders USING orders_idx", CodeRewriteMaintenance, "", "", false},
		{"bare cluster", "CLUSTER", CodeRewriteMaintenance, "", "", false},
		{"truncate", "TRUNCATE orders", CodeTruncateOrLock, "", "", false},
		{"truncate table", "truncate table orders, items", CodeTruncateOrLock, "", "", false},
		{"lock table", "LOCK TABLE orders", CodeTruncateOrLock, "", "", false},
		{"lock exclusive", "LOCK orders IN ACCESS EXCLUSIVE MODE", CodeTruncateOrLock, "", "", false},
		{"lock share", "LOCK TABLE orders IN SHARE MODE", CodeTruncateOrLock, "", "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			findings := Analyze(Postgres, tc.sql)
			if len(findings) != 1 || findings[0].Code != tc.wantCode {
				t.Fatalf("got %v, want [%s]", codes(findings), tc.wantCode)
			}
			got := findings[0]
			if got.SafeSQL != tc.wantSafe || got.FollowUp != tc.wantFollow || got.RunOutsideTransaction != tc.outside {
				t.Errorf("safe=%q follow=%q outside=%v", got.SafeSQL, got.FollowUp, got.RunOutsideTransaction)
			}
			if got.Message == "" || got.Severity != SeverityLock {
				t.Errorf("a finding says why, as a lock: %+v", got)
			}
		})
	}
}

func TestPostgresMoreRulesLeaveTheSafeFormsClean(t *testing.T) {
	for _, sql := range []string{
		"CREATE UNIQUE INDEX CONCURRENTLY orders_ref_key ON orders (ref)",
		"ALTER TABLE orders ADD CONSTRAINT orders_ref_key UNIQUE USING INDEX orders_ref_key",
		"ALTER TABLE orders ADD CONSTRAINT orders_pk PRIMARY KEY USING INDEX orders_pk",
		"ALTER TABLE orders DROP CONSTRAINT orders_ref_key",
		"ALTER TABLE orders ADD COLUMN ref text",
		"DROP INDEX CONCURRENTLY orders_idx",
		"DROP INDEX CONCURRENTLY IF EXISTS orders_idx",
		"REINDEX INDEX CONCURRENTLY orders_idx",
		"REINDEX (VERBOSE) TABLE CONCURRENTLY orders",
		"VACUUM orders",
		"VACUUM (ANALYZE) orders",
		"VACUUM (FULL false) orders",
		"VACUUM (FULL OFF, ANALYZE) orders",
		"ANALYZE orders",
		"LOCK TABLE orders IN ACCESS SHARE MODE",
		"LOCK orders IN ROW EXCLUSIVE MODE",
		"DELETE FROM orders WHERE id = 1",
		"ALTER TYPE status ADD VALUE 'shipped'",
		"ALTER TYPE status ADD VALUE IF NOT EXISTS 'shipped'",
		"SELECT 'TRUNCATE orders; DROP INDEX x; VACUUM FULL t'",
		"-- TRUNCATE orders\nSELECT 1",
		"INSERT INTO notes VALUES ('cluster the REINDEX table')",
	} {
		if findings := Analyze(Postgres, sql); len(findings) != 0 {
			t.Errorf("%q flagged %v", sql, codes(findings))
		}
	}
}

// A new enum value cannot be used until the script that adds it commits.
func TestEnumValueIsFlaggedOnlyWhenLaterStatementsFollowIt(t *testing.T) {
	findings := Analyze(Postgres, "ALTER TYPE status ADD VALUE 'shipped'; UPDATE orders SET s = 'shipped' WHERE id = 1")
	if len(findings) != 1 || findings[0].Code != CodeEnumValueInTransaction || findings[0].Statement != 1 {
		t.Fatalf("got %+v", findings)
	}
	if findings[0].SafeSQL != "ALTER TYPE status ADD VALUE 'shipped'" || !findings[0].RunOutsideTransaction {
		t.Errorf("safe=%q outside=%v", findings[0].SafeSQL, findings[0].RunOutsideTransaction)
	}
	if got := SafeScript("ALTER TYPE status ADD VALUE 'shipped'; UPDATE orders SET s = 'shipped' WHERE id = 1", findings); got != "" {
		t.Errorf("a script that must be split has no single safe version, got %q", got)
	}
	if findings := Analyze(Postgres, "UPDATE orders SET s = 'a' WHERE id = 1; ALTER TYPE status ADD VALUE 'shipped'"); len(findings) != 0 {
		t.Errorf("the last statement flagged: %v", codes(findings))
	}
}
