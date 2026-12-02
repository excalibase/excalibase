package apidiff

import (
	"reflect"
	"testing"
)

func analyze(t *testing.T, dialect Dialect, sql string) Analysis {
	t.Helper()
	return Analyze(sql, dialect)
}

func wantOps(t *testing.T, got Analysis, want ...Op) {
	t.Helper()
	if !reflect.DeepEqual(got.Ops, want) {
		t.Fatalf("ops\n got %#v\nwant %#v (unchecked %v)", got.Ops, want, got.Unchecked)
	}
	if len(got.Unchecked) != 0 {
		t.Fatalf("unexpectedly unchecked: %v", got.Unchecked)
	}
}

func TestParsePostgres(t *testing.T) {
	cases := []struct {
		name, sql string
		want      []Op
	}{
		{"drop table", `DROP TABLE orders`, []Op{DropTable{Table: "orders"}}},
		{"drop several if exists cascade", `drop table if exists public.orders, "Items"`,
			[]Op{DropTable{Table: "orders"}, DropTable{Table: "Items"}}},
		{"drop view", `DROP VIEW order_summary`, []Op{DropTable{Table: "order_summary"}}},
		{"rename table", `ALTER TABLE orders RENAME TO purchases`, []Op{RenameTable{Table: "orders", NewName: "purchases"}}},
		{"rename column", `ALTER TABLE ONLY orders RENAME COLUMN total TO amount`, []Op{RenameColumn{Table: "orders", Column: "total", NewName: "amount"}}},
		{"rename column without keyword", `ALTER TABLE orders RENAME total TO amount`, []Op{RenameColumn{Table: "orders", Column: "total", NewName: "amount"}}},
		{"drop column", `ALTER TABLE orders DROP COLUMN IF EXISTS total RESTRICT`, []Op{DropColumn{Table: "orders", Column: "total"}}},
		{"drop column without keyword", `ALTER TABLE orders DROP total`, []Op{DropColumn{Table: "orders", Column: "total"}}},
		{"type", `ALTER TABLE orders ALTER COLUMN total TYPE bigint USING total::bigint`,
			[]Op{SetColumnType{Table: "orders", Column: "total", DataType: "bigint"}}},
		{"set data type sized", `ALTER TABLE orders ALTER total SET DATA TYPE numeric(12, 2)`,
			[]Op{SetColumnType{Table: "orders", Column: "total", DataType: "numeric"}}},
		{"array type", `ALTER TABLE orders ALTER COLUMN tags TYPE text[]`,
			[]Op{SetColumnType{Table: "orders", Column: "tags", DataType: "ARRAY", ElementType: "text"}}},
		{"set not null", `ALTER TABLE orders ALTER COLUMN total SET NOT NULL`, []Op{SetNotNull{Table: "orders", Column: "total"}}},
		{"drop not null is harmless", `ALTER TABLE orders ALTER COLUMN total DROP NOT NULL`, nil},
		{"drop default", `ALTER TABLE orders ALTER COLUMN total DROP DEFAULT`, []Op{DropDefault{Table: "orders", Column: "total"}}},
		{"set default", `ALTER TABLE orders ALTER COLUMN total SET DEFAULT 0`, []Op{SetDefault{Table: "orders", Column: "total"}}},
		{"drop constraint", `ALTER TABLE orders DROP CONSTRAINT IF EXISTS orders_customer_fk`,
			[]Op{DropForeignKey{Table: "orders", Constraint: "orders_customer_fk"}}},
		{"add nullable", `ALTER TABLE orders ADD COLUMN note text`,
			[]Op{AddColumn{Table: "orders", Column: Column{Name: "note", DataType: "text", Nullable: true}}}},
		{"add not null", `ALTER TABLE orders ADD COLUMN region text NOT NULL`,
			[]Op{AddColumn{Table: "orders", Column: Column{Name: "region", DataType: "text"}}}},
		{"add not null default", `ALTER TABLE orders ADD COLUMN region text NOT NULL DEFAULT 'eu'`,
			[]Op{AddColumn{Table: "orders", Column: Column{Name: "region", DataType: "text", HasDefault: true}}}},
		{"add serial", `ALTER TABLE orders ADD COLUMN seq bigserial`,
			[]Op{AddColumn{Table: "orders", Column: Column{Name: "seq", DataType: "bigint", HasDefault: true}}}},
		{"add primary key column is required", `ALTER TABLE orders ADD COLUMN code varchar(10) PRIMARY KEY`,
			[]Op{AddColumn{Table: "orders", Column: Column{Name: "code", DataType: "varchar"}}}},
		{"add identity", `ALTER TABLE orders ADD COLUMN n int GENERATED ALWAYS AS IDENTITY`,
			[]Op{AddColumn{Table: "orders", Column: Column{Name: "n", DataType: "int", HasDefault: true}}}},
		{"several actions", `ALTER TABLE orders DROP COLUMN total, ADD COLUMN amount numeric NOT NULL DEFAULT 0`,
			[]Op{DropColumn{Table: "orders", Column: "total"},
				AddColumn{Table: "orders", Column: Column{Name: "amount", DataType: "numeric", HasDefault: true}}}},
		{"several statements", "ALTER TABLE a DROP COLUMN x;\nDROP TABLE b;",
			[]Op{DropColumn{Table: "a", Column: "x"}, DropTable{Table: "b"}}},
		{"other schema is not ours", `DROP TABLE other.orders`, nil},
		{"own schema qualified", `ALTER TABLE public.orders DROP COLUMN total`, []Op{DropColumn{Table: "orders", Column: "total"}}},
		{"unquoted names fold", `ALTER TABLE ORDERS DROP COLUMN Total`, []Op{DropColumn{Table: "orders", Column: "total"}}},
		{"quoted names keep case", `ALTER TABLE "Orders" DROP COLUMN "Total"`, []Op{DropColumn{Table: "Orders", Column: "Total"}}},
		{"dml is ignored", `UPDATE orders SET total = 0; SELECT 1; INSERT INTO orders DEFAULT VALUES`, nil},
		{"create table is ignored", `CREATE TABLE x (id int); CREATE INDEX i ON x (id)`, nil},
		{"comments and strings hide statements", "-- DROP TABLE a\n/* DROP TABLE b /* nested */ DROP TABLE c */ SELECT 'DROP TABLE d; ALTER TABLE x DROP COLUMN y'", nil},
		{"dollar quote hides statements", `SELECT $q$ DROP TABLE a; $q$`, nil},
		{"escape string", `SELECT E'it\'s; DROP TABLE a'; DROP TABLE z`, []Op{DropTable{Table: "z"}}},
		{"add column with a key", `ALTER TABLE orders ADD COLUMN referrer_id int REFERENCES customers(id)`,
			[]Op{AddColumn{Table: "orders", Column: Column{Name: "referrer_id", DataType: "int", Nullable: true}},
				AddForeignKey{Table: "orders", Column: "referrer_id", Constraint: "orders_referrer_id_fkey", TargetTable: "customers", TargetColumn: "id"}}},
		{"add column with a named key", `ALTER TABLE orders ADD r int NOT NULL CONSTRAINT fk_r REFERENCES public."Customers" ("Id") ON DELETE CASCADE`,
			[]Op{AddColumn{Table: "orders", Column: Column{Name: "r", DataType: "int"}},
				AddForeignKey{Table: "orders", Column: "r", Constraint: "fk_r", TargetTable: "Customers", TargetColumn: "Id"}}},
		{"key to another schema adds no relationship", `ALTER TABLE orders ADD COLUMN r int REFERENCES other.customers(id)`,
			[]Op{AddColumn{Table: "orders", Column: Column{Name: "r", DataType: "int", Nullable: true}}}},
		{"rename into another schema leaves the API", `ALTER TABLE orders RENAME TO other.orders`, []Op{DropTable{Table: "orders"}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			wantOps(t, analyze(t, Postgres, tc.sql), tc.want...)
		})
	}
}

func TestParseMySQL(t *testing.T) {
	cases := []struct {
		name, sql string
		want      []Op
	}{
		{"drop table backticks", "DROP TABLE `orders`", []Op{DropTable{Table: "orders"}}},
		{"rename table", "RENAME TABLE orders TO purchases, a TO b",
			[]Op{RenameTable{Table: "orders", NewName: "purchases"}, RenameTable{Table: "a", NewName: "b"}}},
		{"alter rename", "ALTER TABLE orders RENAME AS purchases", []Op{RenameTable{Table: "orders", NewName: "purchases"}}},
		{"rename column", "ALTER TABLE orders RENAME COLUMN total TO amount", []Op{RenameColumn{Table: "orders", Column: "total", NewName: "amount"}}},
		{"drop foreign key", "ALTER TABLE orders DROP FOREIGN KEY orders_ibfk_1", []Op{DropForeignKey{Table: "orders", Constraint: "orders_ibfk_1"}}},
		{"modify retypes and loses not null", "ALTER TABLE orders MODIFY COLUMN total bigint",
			[]Op{RedefineColumn{Table: "orders", Column: "total", Definition: Column{Name: "total", DataType: "bigint", Nullable: true}}}},
		{"modify keeps not null", "ALTER TABLE orders MODIFY total int NOT NULL DEFAULT 0",
			[]Op{RedefineColumn{Table: "orders", Column: "total", Definition: Column{Name: "total", DataType: "int", HasDefault: true}}}},
		{"change renames", "ALTER TABLE orders CHANGE total amount decimal(10,2) NOT NULL",
			[]Op{RedefineColumn{Table: "orders", Column: "total", Definition: Column{Name: "amount", DataType: "decimal"}}}},
		{"add auto increment", "ALTER TABLE orders ADD COLUMN n INT NOT NULL AUTO_INCREMENT",
			[]Op{AddColumn{Table: "orders", Column: Column{Name: "n", DataType: "int", HasDefault: true}}}},
		{"hash comment", "# DROP TABLE a\nSELECT 1", nil},
		{"double dash needs a space", "SELECT 1--1; DROP TABLE a", []Op{DropTable{Table: "a"}}},
		{"backslash escape", `SELECT 'it\'s; DROP TABLE a'; DROP TABLE z`, []Op{DropTable{Table: "z"}}},
		{"drop schema qualified own database", "DROP TABLE shop.orders", []Op{DropTable{Table: "orders"}}},
		{"rename into another database leaves the API", "RENAME TABLE orders TO other.orders, a TO shop.b",
			[]Op{DropTable{Table: "orders"}, RenameTable{Table: "a", NewName: "b"}}},
		{"alter rename into another database", "ALTER TABLE orders RENAME TO other.x", []Op{DropTable{Table: "orders"}}},
		{"a MySQL constraint name ending in _pkey is only a name", "ALTER TABLE orders DROP CONSTRAINT orders_pkey",
			[]Op{DropForeignKey{Table: "orders", Constraint: "orders_pkey"}}},
		{"inline references is ignored by MySQL", "ALTER TABLE orders ADD COLUMN r int REFERENCES customers(id)",
			[]Op{AddColumn{Table: "orders", Column: Column{Name: "r", DataType: "int", Nullable: true}}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := Analyze(tc.sql, MySQL.In("shop"))
			wantOps(t, got, tc.want...)
		})
	}
}

func TestUnrecognisedSchemaChangesAreReportedUnchecked(t *testing.T) {
	for _, sql := range []string{
		`ALTER TABLE orders SET SCHEMA archive`,
		`ALTER TABLE orders ALTER COLUMN total SET EXPRESSION AS (1), DROP COLUMN x`,
		`DO $$ BEGIN EXECUTE 'drop table orders'; END $$`,
		`CREATE OR REPLACE VIEW v AS SELECT 1`,
		`DROP FUNCTION f(int)`,
		`DROP SCHEMA public CASCADE`,
		`DROP TYPE mood`,
		`EXECUTE stmt`,
		`CALL migrate()`,
		`ALTER TYPE mood RENAME VALUE 'a' TO 'b'`,
		`ALTER TABLE orders ADD FOREIGN KEY (user_id) REFERENCES users (id)`,
		`ALTER TABLE orders ADD CONSTRAINT fk_u FOREIGN KEY (user_id) REFERENCES users (id)`,
		`ALTER TABLE orders RENAME CONSTRAINT fk_u TO fk_user`,
		`ALTER TABLE orders DROP CONSTRAINT orders_pkey, DROP PRIMARY KEY`,
		`DROP TABLE users CASCADE`,
		`ALTER TABLE orders DROP CONSTRAINT orders_pkey`,
		`ALTER TABLE orders DROP CONSTRAINT orders_email_key CASCADE`,
		`ALTER TABLE orders DROP COLUMN total CASCADE`,
		`ALTER TABLE orders ADD COLUMN r int REFERENCES customers`,
		`ALTER TABLE orders ADD COLUMN r int REFERENCES customers (a, b)`,
	} {
		got := Analyze(sql, Postgres)
		if len(got.Unchecked) == 0 {
			t.Errorf("%q should be unchecked, got ops %v", sql, got.Ops)
		}
	}
}

func TestMixedStatementKeepsWhatItUnderstood(t *testing.T) {
	got := Analyze(`ALTER TABLE orders DROP COLUMN total, ALTER COLUMN id ADD GENERATED ALWAYS AS IDENTITY`, Postgres)
	if len(got.Ops) != 1 || len(got.Unchecked) != 1 {
		t.Fatalf("got ops %v unchecked %v", got.Ops, got.Unchecked)
	}
}

func TestMySQLExecutableCommentsAreReportedUnchecked(t *testing.T) {
	for _, sql := range []string{
		"ALTER TABLE t /*!50000 DROP COLUMN c */",
		"/*!50000 DROP TABLE t */",
	} {
		got := Analyze(sql, MySQL)
		if len(got.Unchecked) == 0 {
			t.Errorf("%q runs as code in MySQL and should be unchecked", sql)
		}
	}
	if got := Analyze("ALTER TABLE t /* DROP COLUMN c */ ADD COLUMN d int", MySQL); len(got.Unchecked) != 0 {
		t.Errorf("a plain comment is not code: %v", got.Unchecked)
	}
}

func TestDropColumnCascadeKeepsTheColumnButIsUnchecked(t *testing.T) {
	got := Analyze(`ALTER TABLE orders DROP COLUMN total CASCADE`, Postgres)
	if !reflect.DeepEqual(got.Ops, []Op{DropColumn{Table: "orders", Column: "total"}}) || len(got.Unchecked) != 1 {
		t.Fatalf("ops %v unchecked %v", got.Ops, got.Unchecked)
	}
}

func TestMySQLRenameIntoAnUnknownDatabaseIsUnchecked(t *testing.T) {
	for _, sql := range []string{"RENAME TABLE orders TO other.orders", "ALTER TABLE orders RENAME TO other.orders",
		"RENAME TABLE shop.orders TO other.orders"} {
		if got := Analyze(sql, MySQL); len(got.Unchecked) != 1 || len(got.Ops) != 0 {
			t.Errorf("%q: ops %v unchecked %v", sql, got.Ops, got.Unchecked)
		}
	}
}

// The MySQL dialect is not told the project's database, so a name qualified
// with any database may be another one's: nothing is claimed about it.
func TestMySQLNameInAnUnknownDatabaseIsUnchecked(t *testing.T) {
	cases := []struct {
		sql  string
		want []Op
	}{
		{"DROP TABLE otherdb.users", nil},
		{"DROP TABLE orders, otherdb.users", []Op{DropTable{Table: "orders"}}},
		{"ALTER TABLE otherdb.users DROP COLUMN email", nil},
		{"RENAME TABLE shop.a TO shop.b", nil},
		{"ALTER TABLE orders ADD CONSTRAINT fk_u FOREIGN KEY (u) REFERENCES otherdb.users (id)", nil},
	}
	for _, tc := range cases {
		got := Analyze(tc.sql, MySQL)
		if !reflect.DeepEqual(got.Ops, tc.want) || len(got.Unchecked) != 1 {
			t.Errorf("%q: ops %v unchecked %v", tc.sql, got.Ops, got.Unchecked)
		}
	}
	wantOps(t, Analyze("DROP TABLE users", MySQL), DropTable{Table: "users"})
	wantOps(t, Analyze("DROP TABLE otherdb.users", MySQL.In("shop")))
	key := Analyze("ALTER TABLE orders ADD COLUMN r int REFERENCES other.customers (id)", Postgres.In(""))
	if len(key.Unchecked) != 1 {
		t.Errorf("a key into an unknown schema: ops %v unchecked %v", key.Ops, key.Unchecked)
	}
}

func TestOpsAndUncheckedCarryTheirStatement(t *testing.T) {
	got := Analyze("SELECT 1;\nALTER TABLE a DROP COLUMN x, DROP COLUMN y; DROP TYPE t", Postgres)
	if !reflect.DeepEqual(got.Statements, []int{2, 2}) {
		t.Fatalf("statements %v", got.Statements)
	}
	if len(got.Unchecked) != 1 || got.Unchecked[0].Statement != 3 || got.Unchecked[0].SQL != "DROP TYPE t" {
		t.Fatalf("unchecked %v", got.Unchecked)
	}
}
