package apidiff

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"

	"github.com/excalibase/provisioning-poc/internal/schema"
)

type fakeSource struct {
	tables      []schema.TableInfo
	columns     map[string][]schema.ColumnInfo
	keys        []schema.RelationshipInfo
	err         error
	reads       int
	columnReads []string
}

func (f *fakeSource) GetTables(context.Context, *sql.DB, string) ([]schema.TableInfo, error) {
	f.reads++
	return f.tables, f.err
}

func (f *fakeSource) GetColumns(_ context.Context, _ *sql.DB, _, table string) ([]schema.ColumnInfo, error) {
	f.columnReads = append(f.columnReads, table)
	return f.columns[table], nil
}

func (f *fakeSource) GetRelationships(context.Context, *sql.DB, string) ([]schema.RelationshipInfo, error) {
	return f.keys, nil
}

func noDB() (*sql.DB, error) { return nil, nil }

func shopSource() *fakeSource {
	text := "now()"
	return &fakeSource{
		tables: []schema.TableInfo{{Name: "orders", Schema: "public", Type: "BASE TABLE"}},
		columns: map[string][]schema.ColumnInfo{"orders": {
			{Name: "id", DataType: "integer"}, {Name: "note", DataType: "text", Nullable: true},
			{Name: "at", DataType: "timestamp", DefaultValue: &text},
		}},
	}
}

func TestRunNamesTheBrokenFieldsAndEndpoints(t *testing.T) {
	review, err := Run(context.Background(), Request{Open: noDB, Source: shopSource(), Script: `ALTER TABLE orders DROP COLUMN note`, Dialect: Postgres, Project: "proj-1"})
	if err != nil {
		t.Fatal(err)
	}
	f := find(t, review.Findings, KindColumnDropped, "orders", "note")
	mustContain(t, f.GraphQL, "PublicOrders.note")
	mustContain(t, f.REST, "GET /proj-1/api/v1/orders?select=note")
	if f.Statement != 1 {
		t.Fatalf("statement %d", f.Statement)
	}
}

func TestRunReadsTheCatalogueOnlyWhenTheSchemaShapeChanges(t *testing.T) {
	source := shopSource()
	for _, script := range []string{`SELECT 1`, `INSERT INTO orders (id) VALUES (1)`, `CREATE INDEX i ON orders (id)`, `ALTER TABLE orders ADD COLUMN extra text`} {
		review, err := Run(context.Background(), Request{Open: noDB, Source: source, Script: script, Dialect: Postgres})
		if err != nil || len(review.Findings) != 0 {
			t.Fatalf("%q: %v %v", script, review, err)
		}
	}
	if source.reads != 0 {
		t.Fatalf("catalogue read %d times for statements that cannot break the API", source.reads)
	}
}

func TestRunReportsWhatItCouldNotRead(t *testing.T) {
	review, err := Run(context.Background(), Request{Open: noDB, Source: shopSource(), Script: `ALTER TABLE orders SET SCHEMA archive`, Dialect: Postgres})
	if err != nil || len(review.Unchecked) != 1 {
		t.Fatalf("%v %v", review, err)
	}
}

func TestRunSurfacesACatalogueFailureAsAnError(t *testing.T) {
	source := shopSource()
	source.err = errors.New("connection refused")
	if _, err := Run(context.Background(), Request{Open: noDB, Source: source, Script: `DROP TABLE orders`, Dialect: Postgres}); err == nil {
		t.Fatal("a failed read must not look like 'nothing breaks'")
	}
}

func TestLoadTreatsADefaultAsOptionalOnInsert(t *testing.T) {
	snapshot, err := Load(context.Background(), nil, shopSource(), Postgres, []string{"orders"})
	if err != nil {
		t.Fatal(err)
	}
	if !snapshot.Tables["orders"].Columns[2].HasDefault || snapshot.Tables["orders"].Columns[0].HasDefault {
		t.Fatalf("%+v", snapshot.Tables["orders"].Columns)
	}
}

func linkedSource() *fakeSource {
	tables := []schema.TableInfo{}
	columns := map[string][]schema.ColumnInfo{}
	for _, name := range []string{"a", "b", "c", "d", "e"} {
		tables = append(tables, schema.TableInfo{Name: name, Schema: "public", Type: "BASE TABLE"})
		columns[name] = []schema.ColumnInfo{{Name: "id", DataType: "integer"}, {Name: "x", DataType: "text", Nullable: true}}
	}
	return &fakeSource{tables: tables, columns: columns, keys: []schema.RelationshipInfo{
		{ConstraintName: "b_c", SourceTable: "b", SourceColumn: "id", TargetTable: "c", TargetColumn: "id"},
		{ConstraintName: "c_d", SourceTable: "c", SourceColumn: "id", TargetTable: "d", TargetColumn: "id"},
	}}
}

// Only the tables a script touches are read, with the tables their keys
// reach, whose relationship fields the change can rename.
func TestRunReadsOnlyTheTablesTheScriptTouches(t *testing.T) {
	source := linkedSource()
	review, err := Run(context.Background(), Request{Open: noDB, Source: source, Script: `ALTER TABLE b DROP COLUMN x`, Dialect: Postgres})
	if err != nil || len(review.Findings) != 1 {
		t.Fatalf("%v %v", review, err)
	}
	slices.Sort(source.columnReads)
	if !slices.Equal(source.columnReads, []string{"b", "c", "d"}) {
		t.Fatalf("read columns of %v", source.columnReads)
	}
}

func TestRunStillSeesRelationshipsOfTouchedTables(t *testing.T) {
	review, err := Run(context.Background(), Request{Open: noDB, Source: linkedSource(), Script: `DROP TABLE c`, Dialect: Postgres})
	if err != nil {
		t.Fatal(err)
	}
	find(t, review.Findings, KindRelationRemoved, "b", "publicId")
	find(t, review.Findings, KindRelationRemoved, "d", "publicC")
}

func TestRunNumbersFindingsAndUncheckedByStatement(t *testing.T) {
	review, err := Run(context.Background(), Request{Open: noDB, Source: shopSource(),
		Script: "SELECT 1; ALTER TABLE orders DROP COLUMN note; DROP TYPE t", Dialect: Postgres})
	if err != nil || len(review.Unchecked) != 1 || review.Unchecked[0].Statement != 3 {
		t.Fatalf("%v %v", review, err)
	}
	if find(t, review.Findings, KindColumnDropped, "orders", "note").Statement != 2 {
		t.Fatalf("%+v", review.Findings)
	}
}

// enumReview runs script against table t (mood USER-DEFINED, note text) in
// public, through the catalogue the handler really reads, with the given enum rows.
func enumReview(t *testing.T, script string, enumRows *sqlmock.Rows) Review {
	t.Helper()
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	mock.ExpectQuery(`FROM information_schema.tables`).WithArgs("public").
		WillReturnRows(sqlmock.NewRows([]string{"name", "schema", "type"}).AddRow("t", "public", "BASE TABLE"))
	mock.ExpectQuery(`pg_constraint`).WithArgs("public").
		WillReturnRows(sqlmock.NewRows([]string{"c", "st", "sc", "tt", "tc", "od", "ou"}))
	mock.ExpectQuery(`FROM information_schema.columns`).WithArgs("public", "t").
		WillReturnRows(sqlmock.NewRows([]string{"c", "t", "n", "d", "o", "l", "p", "s", "e", "pk", "u"}).
			AddRow("mood", "USER-DEFINED", "YES", nil, 1, nil, nil, nil, "", false, false).
			AddRow("note", "text", "YES", nil, 2, nil, nil, nil, "", false, false))
	mock.ExpectQuery(`pg_enum[\s\S]*ORDER BY n.nspname, t.typname`).WithArgs("public").WillReturnRows(enumRows)
	open := func() (*sql.DB, error) { return db, nil }
	review, err := Run(context.Background(), Request{Open: open, Source: PostgresSource(schema.NewIntrospector()),
		Script: script, Dialect: Postgres})
	if err != nil {
		t.Fatal(err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
	return review
}

func enumRows() *sqlmock.Rows {
	return sqlmock.NewRows([]string{"schema", "type", "labels", "table", "column"})
}

// The enum labels come from the catalogue the handler really reads.
func TestPostgresEnumColumnsLoadThroughTheIntrospector(t *testing.T) {
	review := enumReview(t, `ALTER TABLE t ALTER COLUMN mood TYPE text, ALTER COLUMN note TYPE level USING note::level`,
		enumRows().AddRow("public", "mood", "happy,sad", "t", "mood").AddRow("public", "level", "low,high", "", ""))
	if f := find(t, review.Findings, KindTypeChanged, "t", "mood"); f.From != "enum mood(happy,sad)" || f.To != "String" {
		t.Fatalf("%+v", f)
	}
	if f := find(t, review.Findings, KindTypeChanged, "t", "note"); f.To != "enum level(low,high)" {
		t.Fatalf("%+v", f)
	}
}

// Two enum types may share a name in different schemas: a bare name is the
// one in the snapshot's schema, a qualified name the one it names.
func TestEnumsOfTheSameNameInTwoSchemasStayApart(t *testing.T) {
	rows := func() *sqlmock.Rows {
		return enumRows().AddRow("public", "level", "low,high", "", "").AddRow("audit", "level", "info,warn", "t", "mood")
	}
	review := enumReview(t, `ALTER TABLE t ALTER COLUMN note TYPE level`, rows())
	if f := find(t, review.Findings, KindTypeChanged, "t", "note"); f.To != "enum level(low,high)" {
		t.Fatalf("bare name: %+v", f)
	}
	review = enumReview(t, `ALTER TABLE t ALTER COLUMN note TYPE audit.level`, rows())
	if f := find(t, review.Findings, KindTypeChanged, "t", "note"); f.To != "enum level(info,warn)" {
		t.Fatalf("qualified name: %+v", f)
	}
	if review := enumReview(t, `ALTER TABLE t ALTER COLUMN mood TYPE audit.level`, rows()); len(review.Findings) != 0 {
		t.Fatalf("same enum: %+v", review.Findings)
	}
	review = enumReview(t, `ALTER TABLE t ALTER COLUMN mood TYPE other.level`, rows())
	if f := find(t, review.Findings, KindTypeChanged, "t", "mood"); f.To != "String" {
		t.Fatalf("a schema with no such enum: %+v", f)
	}
}

// A quoted type name keeps its case, as Postgres keeps it; an unquoted one folds.
func TestAQuotedEnumNameKeepsItsCase(t *testing.T) {
	rows := func() *sqlmock.Rows { return enumRows().AddRow("public", "Mood", "happy,sad", "t", "mood") }
	if review := enumReview(t, `ALTER TABLE t ALTER COLUMN mood TYPE "Mood"`, rows()); len(review.Findings) != 0 {
		t.Fatalf("same enum: %+v", review.Findings)
	}
	if review := enumReview(t, `ALTER TABLE t ALTER COLUMN mood TYPE public."Mood"`, rows()); len(review.Findings) != 0 {
		t.Fatalf("same enum, qualified: %+v", review.Findings)
	}
	review := enumReview(t, `ALTER TABLE t ALTER COLUMN mood TYPE Mood`, rows())
	if f := find(t, review.Findings, KindTypeChanged, "t", "mood"); f.To != "String" {
		t.Fatalf("unquoted folds to mood, which is no enum: %+v", f)
	}
}
