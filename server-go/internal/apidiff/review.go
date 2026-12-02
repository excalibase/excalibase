package apidiff

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/excalibase/provisioning-poc/internal/schema"
)

// Source is the catalogue a snapshot is read from: the Postgres introspector
// or the MySQL catalogue.
type Source interface {
	GetTables(ctx context.Context, db *sql.DB, schemaName string) ([]schema.TableInfo, error)
	GetColumns(ctx context.Context, db *sql.DB, schemaName, table string) ([]schema.ColumnInfo, error)
	GetRelationships(ctx context.Context, db *sql.DB, schemaName string) ([]schema.RelationshipInfo, error)
}

// Review is what a script does to the API: what it breaks, and the
// statements that could not be read, about which nothing is claimed.
type Review struct {
	Findings  []Finding
	Unchecked []string
}

// Run reads script as d and lists the GraphQL fields and REST endpoints it
// breaks. The catalogue is read only when the script changes the schema
// shape, and nothing is ever written: the change is applied to a copy.
func Run(ctx context.Context, open func() (*sql.DB, error), source Source, script string, d Dialect) (Review, error) {
	analysis := Analyze(script, d)
	review := Review{Unchecked: analysis.Unchecked}
	if !canBreakClients(analysis.Ops) {
		return review, nil
	}
	db, err := open()
	if err != nil {
		return review, fmt.Errorf("open the project database: %w", err)
	}
	snapshot, err := Load(ctx, db, source, d)
	if err != nil {
		return review, fmt.Errorf("read the schema: %w", err)
	}
	review.Findings = Check(snapshot, analysis.Ops)
	return review, nil
}

// Load reads the schema d points at into a Snapshot.
func Load(ctx context.Context, db *sql.DB, source Source, d Dialect) (Snapshot, error) {
	tables, err := source.GetTables(ctx, db, d.Schema)
	if err != nil {
		return Snapshot{}, err
	}
	snapshot := Snapshot{Schema: d.Schema, MySQL: d.MySQL, Tables: make(map[string]Table, len(tables))}
	for _, info := range tables {
		columns, err := source.GetColumns(ctx, db, d.Schema, info.Name)
		if err != nil {
			return Snapshot{}, err
		}
		snapshot.Schema = info.Schema
		snapshot.Tables[info.Name] = tableOf(info, columns)
	}
	if snapshot.Keys, err = source.GetRelationships(ctx, db, d.Schema); err != nil {
		return Snapshot{}, err
	}
	if snapshot.Schema != "public" {
		snapshot.Profile = snapshot.Schema
	}
	return snapshot, nil
}

func tableOf(info schema.TableInfo, columns []schema.ColumnInfo) Table {
	table := Table{Name: info.Name, View: info.Type == "VIEW", Columns: make([]Column, 0, len(columns))}
	for _, column := range columns {
		table.Columns = append(table.Columns, Column{
			Name: column.Name, DataType: column.DataType, ElementType: column.ElementType,
			Nullable: column.Nullable, HasDefault: column.DefaultValue != nil,
		})
	}
	return table
}

// canBreakClients is false for a script of changes no client can notice, so
// the catalogue is not read for them: a new column that may be left out.
func canBreakClients(ops []Op) bool {
	for _, op := range ops {
		if add, isAdd := op.(AddColumn); !isAdd || requiredOnInsert(add.Column) {
			return true
		}
	}
	return false
}
