package apidiff

import (
	"context"
	"database/sql"
	"errors"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/schema"
)

type fakeSource struct {
	tables  []schema.TableInfo
	columns map[string][]schema.ColumnInfo
	keys    []schema.RelationshipInfo
	err     error
	reads   int
}

func (f *fakeSource) GetTables(context.Context, *sql.DB, string) ([]schema.TableInfo, error) {
	f.reads++
	return f.tables, f.err
}

func (f *fakeSource) GetColumns(_ context.Context, _ *sql.DB, _, table string) ([]schema.ColumnInfo, error) {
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
	review, err := Run(context.Background(), noDB, shopSource(), `ALTER TABLE orders DROP COLUMN note`, Postgres)
	if err != nil {
		t.Fatal(err)
	}
	f := find(t, review.Findings, KindColumnDropped, "orders", "note")
	mustContain(t, f.GraphQL, "PublicOrders.note")
}

func TestRunReadsTheCatalogueOnlyWhenTheSchemaShapeChanges(t *testing.T) {
	source := shopSource()
	for _, script := range []string{`SELECT 1`, `INSERT INTO orders (id) VALUES (1)`, `CREATE INDEX i ON orders (id)`, `ALTER TABLE orders ADD COLUMN extra text`} {
		review, err := Run(context.Background(), noDB, source, script, Postgres)
		if err != nil || len(review.Findings) != 0 {
			t.Fatalf("%q: %v %v", script, review, err)
		}
	}
	if source.reads != 0 {
		t.Fatalf("catalogue read %d times for statements that cannot break the API", source.reads)
	}
}

func TestRunReportsWhatItCouldNotRead(t *testing.T) {
	review, err := Run(context.Background(), noDB, shopSource(), `ALTER TABLE orders SET SCHEMA archive`, Postgres)
	if err != nil || len(review.Unchecked) != 1 {
		t.Fatalf("%v %v", review, err)
	}
}

func TestRunSurfacesACatalogueFailureAsAnError(t *testing.T) {
	source := shopSource()
	source.err = errors.New("connection refused")
	if _, err := Run(context.Background(), noDB, source, `DROP TABLE orders`, Postgres); err == nil {
		t.Fatal("a failed read must not look like 'nothing breaks'")
	}
}

func TestLoadTreatsADefaultAsOptionalOnInsert(t *testing.T) {
	snapshot, err := Load(context.Background(), nil, shopSource(), Postgres)
	if err != nil {
		t.Fatal(err)
	}
	if !snapshot.Tables["orders"].Columns[2].HasDefault || snapshot.Tables["orders"].Columns[0].HasDefault {
		t.Fatalf("%+v", snapshot.Tables["orders"].Columns)
	}
}
