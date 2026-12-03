package backfill

import (
	"strings"
	"testing"
)

func fixturePlan(d Dialect, where string) Plan {
	return Plan{Dialect: d, Key: "id", BatchSize: 1000,
		Statement: Statement{Schema: "public", Table: "orders", Set: "total = 0", Where: where, Targets: []string{"total"}}}
}

func TestPlanSQLPostgres(t *testing.T) {
	p := fixturePlan(Postgres, "total IS NULL")
	if got, want := p.BoundSQL(true), `SELECT "id" FROM "public"."orders" WHERE "id" > $1 AND "id" <= $2 ORDER BY "id" LIMIT 1 OFFSET 999`; got != want {
		t.Fatalf("got %s", got)
	}
	if got, want := p.BoundSQL(false), `SELECT "id" FROM "public"."orders" WHERE "id" <= $1 ORDER BY "id" LIMIT 1 OFFSET 999`; got != want {
		t.Fatalf("got %s", got)
	}
	if got, want := p.UpdateSQL(true), `UPDATE "public"."orders" SET total = 0 WHERE "id" > $1 AND "id" <= $2 AND (total IS NULL)`; got != want {
		t.Fatalf("got %s", got)
	}
	if got := fixturePlan(Postgres, "").UpdateSQL(false); got != `UPDATE "public"."orders" SET total = 0 WHERE "id" <= $1` {
		t.Fatalf("got %s", got)
	}
}

func TestPlanSQLMySQL(t *testing.T) {
	p := fixturePlan(MySQL, "")
	p.Statement.Schema = ""
	if got, want := p.UpdateSQL(true), "UPDATE `orders` SET total = 0 WHERE `id` > ? AND `id` <= ?"; got != want {
		t.Fatalf("got %s", got)
	}
	if !strings.Contains(p.BoundSQL(true), "`id` > ? AND `id` <= ?") {
		t.Fatal(p.BoundSQL(true))
	}
}

func TestQuotingEscapesTheName(t *testing.T) {
	p := fixturePlan(Postgres, "")
	p.Key = `we"ird`
	if !strings.Contains(p.MaxKeySQL(), `"we""ird"`) {
		t.Fatal(p.MaxKeySQL())
	}
	m := fixturePlan(MySQL, "")
	m.Key = "we`ird"
	if !strings.Contains(m.MaxKeySQL(), "`we``ird`") {
		t.Fatal(m.MaxKeySQL())
	}
}

// A user condition can never reach outside its brackets: ParseUpdate refuses
// unbalanced ones, and UpdateSQL puts the range first.
func TestHostileConditionCannotWidenTheRange(t *testing.T) {
	for _, where := range []string{"1=1) OR (1=1", "1=1 --", "x) ; DROP TABLE t; --"} {
		if _, err := ParseUpdate("UPDATE o SET a = 1 WHERE "+where, Postgres); err == nil {
			t.Errorf("accepted hostile condition %q", where)
		}
	}
}

func TestValidate(t *testing.T) {
	p := fixturePlan(Postgres, "")
	if err := p.Validate(); err != nil {
		t.Fatal(err)
	}
	for name, mutate := range map[string]func(*Plan){
		"no key":       func(p *Plan) { p.Key = "" },
		"zero batch":   func(p *Plan) { p.BatchSize = 0 },
		"sets the key": func(p *Plan) { p.Statement.Targets = []string{"ID"} },
	} {
		q := fixturePlan(Postgres, "")
		mutate(&q)
		if q.Validate() == nil {
			t.Errorf("%s accepted", name)
		}
	}
}

func TestKeyTypeOK(t *testing.T) {
	cases := []struct {
		d    Dialect
		typ  string
		want bool
	}{
		{Postgres, "bigint", true}, {Postgres, "uuid", true}, {Postgres, "integer", true},
		{Postgres, "text", false}, {Postgres, "character varying(20)", false}, {Postgres, "numeric", false},
		{MySQL, "bigint(20) unsigned", true}, {MySQL, "int(11)", true}, {MySQL, "binary(16)", false},
		{MySQL, "varchar(36)", false}, {MySQL, "decimal(10,2)", false},
	}
	for _, tc := range cases {
		if got := KeyTypeOK(tc.d, tc.typ); got != tc.want {
			t.Errorf("%v %q: got %v", tc.d, tc.typ, got)
		}
	}
}
