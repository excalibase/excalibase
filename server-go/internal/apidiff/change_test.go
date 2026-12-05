package apidiff

import (
	"strings"
	"testing"
)

func TestScript_WritesEachStructuredChangeAsOneStatementWithQuotedNames(t *testing.T) {
	script, err := Script([]Change{
		{Op: ChangeDropTable, Table: "old orders"},
		{Op: ChangeRenameTable, Table: "orders", NewName: "sales"},
		{Op: ChangeDropColumn, Table: "orders", Column: "note"},
		{Op: ChangeRenameColumn, Table: "orders", Column: "total", NewName: "amount"},
		{Op: ChangeSetColumnType, Table: "orders", Column: "total", DataType: "numeric(10,2)"},
		{Op: ChangeSetNotNull, Table: "orders", Column: "note"},
		{Op: ChangeDropDefault, Table: "orders", Column: "note"},
	}, Postgres)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		`DROP TABLE "old orders"`,
		`ALTER TABLE "orders" RENAME TO "sales"`,
		`ALTER TABLE "orders" DROP COLUMN "note"`,
		`ALTER TABLE "orders" RENAME COLUMN "total" TO "amount"`,
		`ALTER TABLE "orders" ALTER COLUMN "total" TYPE numeric(10,2)`,
		`ALTER TABLE "orders" ALTER COLUMN "note" SET NOT NULL`,
		`ALTER TABLE "orders" ALTER COLUMN "note" DROP DEFAULT`,
	}
	if got := strings.Split(script, ";\n"); len(got) != len(want) {
		t.Fatalf("%q", script)
	} else {
		for i := range want {
			if strings.TrimSuffix(got[i], ";") != want[i] {
				t.Errorf("statement %d = %q, want %q", i+1, got[i], want[i])
			}
		}
	}
}

func TestScript_AQuoteInANameCannotEndTheIdentifier(t *testing.T) {
	script, err := Script([]Change{{Op: ChangeDropTable, Table: `a"; DROP TABLE users; --`}}, Postgres)
	if err != nil {
		t.Fatal(err)
	}
	if script != `DROP TABLE "a""; DROP TABLE users; --"` {
		t.Fatalf("%q", script)
	}
	analysis := Analyze(script, Postgres)
	if len(analysis.Ops) != 1 {
		t.Fatalf("the name was read as %d statements: %+v", len(analysis.Ops), analysis.Ops)
	}
}

func TestScript_RefusesWhatItCannotWriteSafely(t *testing.T) {
	cases := map[string]Change{
		"unknown op":        {Op: "truncate", Table: "t"},
		"no table":          {Op: ChangeDropTable},
		"no column":         {Op: ChangeDropColumn, Table: "t"},
		"no new name":       {Op: ChangeRenameTable, Table: "t"},
		"no type":           {Op: ChangeSetColumnType, Table: "t", Column: "c"},
		"a type with SQL":   {Op: ChangeSetColumnType, Table: "t", Column: "c", DataType: "int; DROP TABLE x"},
		"a newline in name": {Op: ChangeDropTable, Table: "a\nb"},
		"a NUL in name":     {Op: ChangeDropTable, Table: "a\x00b"},
		"a long name":       {Op: ChangeDropTable, Table: strings.Repeat("a", 200)},
	}
	for name, change := range cases {
		if _, err := Script([]Change{change}, Postgres); err == nil {
			t.Errorf("%s was written", name)
		}
	}
	if _, err := Script(nil, Postgres); err == nil {
		t.Error("an empty list was written")
	}
	many := make([]Change, MaxChanges+1)
	for i := range many {
		many[i] = Change{Op: ChangeDropTable, Table: "t"}
	}
	if _, err := Script(many, Postgres); err == nil {
		t.Error("too many changes were written")
	}
	if _, err := Script(many[:MaxChanges], Postgres); err != nil {
		t.Errorf("the limit itself was refused: %v", err)
	}
}

func TestScript_MySQLQuotesWithBackticksAndRefusesWhatNeedsAFullDefinition(t *testing.T) {
	script, err := Script([]Change{{Op: ChangeDropColumn, Table: "or`ders", Column: "note"}}, MySQL)
	if err != nil || script != "ALTER TABLE `or``ders` DROP COLUMN `note`" {
		t.Fatalf("%q %v", script, err)
	}
	for _, op := range []string{ChangeSetColumnType, ChangeSetNotNull, ChangeDropDefault} {
		if _, err := Script([]Change{{Op: op, Table: "t", Column: "c", DataType: "int"}}, MySQL); err == nil {
			t.Errorf("%s was written for MySQL", op)
		}
	}
}

func TestScript_TypeAllowListIsOneTypeNotAClause(t *testing.T) {
	refused := []string{
		"int drop column x", "int using c", "varchar(10) collate C", "int not null", "text default 'x'",
		"integer primary key", "int generated always", "numeric(10,2) unique", "timestamp with zone", "double precision x", "double precision(5)", "timestamp with time zone(3)",
		"public.double precision", "double preciſion", "timeſtamp with time zone", "timestamp with time zoné", "public.character varying(5)", "time with time zone(2)",
	}
	for _, dataType := range refused {
		_, err := Script([]Change{{Op: ChangeSetColumnType, Table: "t", Column: "c", DataType: dataType}}, Postgres)
		if err == nil {
			t.Errorf("%q was written", dataType)
		}
	}
	accepted := []string{
		"integer", "numeric(10,2)", "numeric(10, 2)", "varchar(255)", "text[]", "int[][]", "public.mood", "double precision",
		"character varying(20)", "bit varying(8)", "timestamp with time zone", "timestamp(3) with time zone", "timestamp(3) without time zone",
		"time with time zone", "public.mood[]", "DOUBLE PRECISION", "TIMESTAMP WITH TIME ZONE", "Character Varying(5)",
	}
	for _, dataType := range accepted {
		if _, err := Script([]Change{{Op: ChangeSetColumnType, Table: "t", Column: "c", DataType: dataType}}, Postgres); err != nil {
			t.Errorf("%q was refused: %v", dataType, err)
		}
	}
}

func TestScript_ARuneThatEndsALineIsAControlCharacter(t *testing.T) {
	for _, value := range []string{"a\tb", "a\x1bb", "a b", "a b", "a\u0085b", "a\x7fb"} {
		if _, err := Script([]Change{{Op: ChangeDropTable, Table: value}}, Postgres); err == nil {
			t.Errorf("%q was written", value)
		}
	}
	if _, err := Script([]Change{{Op: ChangeDropTable, Table: "tabla ñandú"}}, Postgres); err != nil {
		t.Errorf("an accented name was refused: %v", err)
	}
}

func TestScript_NameLengthFollowsTheEngine(t *testing.T) {
	cases := []struct {
		dialect Dialect
		name    string
		ok      bool
	}{
		{Postgres, strings.Repeat("a", 63), true},
		{Postgres, strings.Repeat("a", 64), false},
		{Postgres, strings.Repeat("é", 32), false},
		{MySQL, strings.Repeat("a", 64), true},
		{MySQL, strings.Repeat("a", 65), false},
		{MySQL, strings.Repeat("é", 64), true},
		{MySQL, strings.Repeat("é", 65), false},
	}
	for _, tc := range cases {
		_, err := Script([]Change{{Op: ChangeDropTable, Table: tc.name}}, tc.dialect)
		if (err == nil) != tc.ok {
			t.Errorf("%d-byte name on mysql=%v: err = %v, want ok=%v", len(tc.name), tc.dialect.MySQL, err, tc.ok)
		}
	}
}
