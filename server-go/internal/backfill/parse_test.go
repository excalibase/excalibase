package backfill

import (
	"strings"
	"testing"
)

func TestParseUpdateAcceptsThePlainForm(t *testing.T) {
	cases := []struct {
		name, sql string
		d         Dialect
		want      Statement
	}{
		{"set only", `UPDATE orders SET total = 0`, Postgres, Statement{Table: "orders", Set: "total = 0", Targets: []string{"total"}}},
		{"where", `update public.orders set a = 1, b = 'x;y' where c is null;`, Postgres,
			Statement{Schema: "public", Table: "orders", Set: "a = 1, b = 'x;y'", Where: "c is null", Targets: []string{"a", "b"}}},
		{"quoted names", `UPDATE "My Orders" SET "Total" = 1 WHERE "Total" IS NULL`, Postgres,
			Statement{Table: "My Orders", Set: `"Total" = 1`, Where: `"Total" IS NULL`, Targets: []string{"total"}}},
		{"subselect in value", `UPDATE o SET a = (SELECT max(x) FROM t ORDER BY 1 LIMIT 1) WHERE b IN (SELECT id FROM u)`, Postgres,
			Statement{Table: "o", Set: "a = (SELECT max(x) FROM t ORDER BY 1 LIMIT 1)", Where: "b IN (SELECT id FROM u)", Targets: []string{"a"}}},
		{"mysql", "UPDATE `orders` SET `a` = 1 WHERE `b` > 3", MySQL,
			Statement{Table: "orders", Set: "`a` = 1", Where: "`b` > 3", Targets: []string{"a"}}},
		{"dollar string", `UPDATE o SET a = $q$ ; -- $q$ WHERE b = 1`, Postgres,
			Statement{Table: "o", Set: "a = $q$ ; -- $q$", Where: "b = 1", Targets: []string{"a"}}},
		{"unicode before where", `UPDATE o SET a = 'é€' WHERE b = 'ü'`, Postgres,
			Statement{Table: "o", Set: "a = 'é€'", Where: "b = 'ü'", Targets: []string{"a"}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ParseUpdate(tc.sql, tc.d)
			if err != nil {
				t.Fatal(err)
			}
			if got.Schema != tc.want.Schema || got.Table != tc.want.Table || got.Set != tc.want.Set ||
				got.Where != tc.want.Where || strings.Join(got.Targets, ",") != strings.Join(tc.want.Targets, ",") {
				t.Fatalf("got %+v want %+v", got, tc.want)
			}
		})
	}
}

func TestParseUpdateRefuses(t *testing.T) {
	cases := map[string]string{
		"not an update":      `DELETE FROM o`,
		"two statements":     `UPDATE o SET a = 1; UPDATE o SET a = 2`,
		"comment":            `UPDATE o SET a = 1 -- WHERE x`,
		"block comment":      `UPDATE o SET a = 1 /* x */`,
		"alias":              `UPDATE o x SET a = 1`,
		"only":               `UPDATE ONLY o SET a = 1`,
		"from":               `UPDATE o SET a = t.b FROM t WHERE t.id = o.id`,
		"returning":          `UPDATE o SET a = 1 RETURNING *`,
		"order by":           `UPDATE o SET a = 1 ORDER BY id`,
		"limit":              `UPDATE o SET a = 1 LIMIT 10`,
		"join":               `UPDATE o JOIN t ON t.id = o.id SET a = 1`,
		"tuple set":          `UPDATE o SET (a, b) = (1, 2)`,
		"reads own target":   `UPDATE o SET n = n + 1`,
		"reads other target": `UPDATE o SET a = b, b = 1`,
		"unbalanced close":   `UPDATE o SET a = 1 WHERE b) OR (c`,
		"unbalanced open":    `UPDATE o SET a = (1 WHERE b = 2`,
		"unclosed string":    `UPDATE o SET a = 'x`,
		"empty where":        `UPDATE o SET a = 1 WHERE`,
		"no assignment":      `UPDATE o SET`,
		"cte":                `WITH x AS (SELECT 1) UPDATE o SET a = 1`,
		"for":                `UPDATE o SET a = 1 WHERE b = 1 FOR UPDATE`,
	}
	for name, sql := range cases {
		t.Run(name, func(t *testing.T) {
			if got, err := ParseUpdate(sql, Postgres); err == nil {
				t.Fatalf("accepted %q as %+v", sql, got)
			}
		})
	}
}

func TestParseUpdateMySQLHashIsAComment(t *testing.T) {
	if _, err := ParseUpdate("UPDATE o SET a = 1 # x", MySQL); err == nil {
		t.Fatal("a # comment can hide the batch bounds in MySQL")
	}
	if _, err := ParseUpdate("UPDATE o SET a = '#' ", Postgres); err != nil {
		t.Fatal(err)
	}
}

// A MySQL double quote is a string with backslash escapes, so a quote escaped
// inside it cannot hide the end of the statement from the scanner.
func TestParseUpdateMySQLDoubleQuoteHidesNoComment(t *testing.T) {
	hostile := `UPDATE t SET a = "\"" , b = 1 WHERE id > 1 OR true -- "`
	if got, err := ParseUpdate(hostile, MySQL); err == nil {
		t.Fatalf("accepted %+v", got)
	}
	got, err := ParseUpdate(`UPDATE t SET a = "x\"y" WHERE b = 1`, MySQL)
	if err != nil || got.Set != `a = "x\"y"` {
		t.Fatalf("%+v %v", got, err)
	}
}

func TestParseUpdateRefusesPlaceholders(t *testing.T) {
	for _, sql := range []string{`UPDATE o SET a = 1 WHERE id = $2`, `UPDATE o SET a = $1`} {
		if _, err := ParseUpdate(sql, Postgres); err == nil {
			t.Errorf("accepted %q", sql)
		}
	}
	if _, err := ParseUpdate(`UPDATE o SET a = 1 WHERE id = ?`, MySQL); err == nil {
		t.Error("accepted ? on MySQL")
	}
	if _, err := ParseUpdate(`UPDATE o SET a = 1 WHERE data ? 'k'`, Postgres); err != nil {
		t.Errorf("? is a jsonb operator on Postgres: %v", err)
	}
	if _, err := ParseUpdate(`UPDATE o SET a = '$1 ?'`, Postgres); err != nil {
		t.Errorf("a placeholder inside a string is text: %v", err)
	}
}

func TestParseUpdateMySQLKeepsTheCaseOfNames(t *testing.T) {
	got, err := ParseUpdate("UPDATE Orders SET Total = 1", MySQL)
	if err != nil || got.Table != "Orders" {
		t.Fatalf("%+v %v", got, err)
	}
	if pg, _ := ParseUpdate("UPDATE Orders SET Total = 1", Postgres); pg.Table != "orders" {
		t.Fatalf("Postgres folds unquoted names: %+v", pg)
	}
}
