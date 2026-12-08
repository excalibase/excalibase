package migrationcheck

import "testing"

// EXC-974: ADD COLUMN ... NOT NULL with no default fails on a table that has rows. 8 such statements in the measured
// corpus (supabase/auth and ory/kratos, MIT and Apache-2.0), none on a table the same file created.
func TestAddNotNullColumnWithoutADefaultOffersTheThreeStepWay(t *testing.T) {
	cases := []struct{ name, sql, wantSafe, wantFollow string }{
		{"plain", "ALTER TABLE orders ADD COLUMN region text NOT NULL", "ALTER TABLE orders ADD COLUMN region text",
			"ALTER TABLE orders ADD CONSTRAINT region_not_null CHECK (region IS NOT NULL) NOT VALID; " +
				"ALTER TABLE orders VALIDATE CONSTRAINT region_not_null; ALTER TABLE orders ALTER COLUMN region SET NOT NULL; " +
				"ALTER TABLE orders DROP CONSTRAINT region_not_null"},
		{"without the COLUMN keyword", "alter table orders add region text not null", "alter table orders add region text",
			"ALTER TABLE orders ADD CONSTRAINT region_not_null CHECK (region IS NOT NULL) NOT VALID; " +
				"ALTER TABLE orders VALIDATE CONSTRAINT region_not_null; ALTER TABLE orders ALTER COLUMN region SET NOT NULL; " +
				"ALTER TABLE orders DROP CONSTRAINT region_not_null"},
		{"if not exists, with a reference", "ALTER TABLE orders ADD COLUMN IF NOT EXISTS shop_id uuid NOT NULL REFERENCES shops (id)", "", ""},
		{"beside another action", "ALTER TABLE orders ADD COLUMN region text NOT NULL, ADD COLUMN note text", "", ""},
		{"schema-qualified", "ALTER TABLE app.orders ADD COLUMN region text NOT NULL", "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			findings := Analyze(Postgres, tc.sql)
			if len(findings) != 1 || findings[0].Code != CodeAddNotNullNoDefault || findings[0].Severity != SeverityLock || findings[0].Message == "" {
				t.Fatalf("got %+v", findings)
			}
			if findings[0].SafeSQL != tc.wantSafe || findings[0].FollowUp != tc.wantFollow {
				t.Errorf("safe=%q follow=%q", findings[0].SafeSQL, findings[0].FollowUp)
			}
		})
	}
}

func TestANotNullColumnThatCannotFailIsLeftAlone(t *testing.T) {
	for _, sql := range []string{
		"ALTER TABLE orders ADD COLUMN region text",
		"ALTER TABLE orders ADD COLUMN region text NULL",
		"ALTER TABLE orders ADD COLUMN region text NOT NULL DEFAULT 'eu'",
		"ALTER TABLE orders ADD COLUMN region text DEFAULT 'eu' NOT NULL",
		"ALTER TABLE orders ADD COLUMN created timestamptz NOT NULL DEFAULT now()",
		"ALTER TABLE orders ADD COLUMN id bigserial NOT NULL",
		"ALTER TABLE orders ADD COLUMN n int GENERATED ALWAYS AS IDENTITY NOT NULL",
		"ALTER TABLE orders ADD COLUMN total int GENERATED ALWAYS AS (a + b) STORED NOT NULL",
		"ALTER TABLE orders ADD CONSTRAINT region_not_null CHECK (region IS NOT NULL) NOT VALID",
		"ALTER TABLE orders ALTER COLUMN region SET NOT NULL, ADD COLUMN note text",
		"CREATE TABLE orders (region text NOT NULL)",
		"SELECT 'ALTER TABLE orders ADD COLUMN region text NOT NULL'",
	} {
		for _, code := range codes(Analyze(Postgres, sql)) {
			if code == CodeAddNotNullNoDefault {
				t.Errorf("%q flagged", sql)
			}
		}
	}
}

// The table is new and empty, so the column cannot fail.
func TestNotNullColumnOnATableTheScriptCreatedIsLeftAlone(t *testing.T) {
	script := "CREATE TABLE orders (id int);\nALTER TABLE orders ADD COLUMN region text NOT NULL"
	if got := codes(Analyze(Postgres, script)); len(got) != 0 {
		t.Errorf("got %v", got)
	}
}

// MySQL fills existing rows with the type's implicit default instead of failing, so it is not this rule's problem.
func TestMySQLAddNotNullColumnDoesNotFail(t *testing.T) {
	for _, code := range codes(Analyze(MySQL, "ALTER TABLE orders ADD COLUMN region varchar(20) NOT NULL, ALGORITHM=INSTANT")) {
		if code == CodeAddNotNullNoDefault {
			t.Error("flagged on MySQL")
		}
	}
}

func TestOneSetOfAddedColumnsFlagsOnlyTheNotNullOne(t *testing.T) {
	sql := "ALTER TABLE orders ADD COLUMN a int NOT NULL DEFAULT 0, ADD COLUMN b int NOT NULL"
	if got := codes(Analyze(Postgres, sql)); len(got) != 1 || got[0] != CodeAddNotNullNoDefault {
		t.Errorf("got %v", got)
	}
}
