package apidiff

import (
	"context"
	"database/sql"
	"fmt"
	"maps"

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
	Unchecked []Unread
}

// Request is one script to review against a project's schema.
type Request struct {
	Open    func() (*sql.DB, error)
	Source  Source
	Script  string
	Dialect Dialect
	Project string
}

// Run reads the script and lists the GraphQL fields and REST endpoints it
// breaks. The catalogue is read only when the script changes the schema
// shape, and then only for the tables it touches; nothing is ever written:
// the change is applied to a copy.
func Run(ctx context.Context, req Request) (Review, error) {
	analysis := Analyze(req.Script, req.Dialect)
	review := Review{Unchecked: analysis.Unchecked}
	if !canBreakClients(analysis.Ops) {
		return review, nil
	}
	db, err := req.Open()
	if err != nil {
		return review, fmt.Errorf("open the project database: %w", err)
	}
	snapshot, err := Load(ctx, db, req.Source, req.Dialect, touchedTables(analysis.Ops))
	if err != nil {
		return review, fmt.Errorf("read the schema: %w", err)
	}
	snapshot.Project = req.Project
	review.Findings = Check(snapshot, analysis)
	return review, nil
}

func touchedTables(ops []Op) []string {
	var tables []string
	for _, op := range ops {
		tables = append(tables, op.tables()...)
	}
	return tables
}

// Load reads the schema d points at into a Snapshot: every key, and the
// columns of the touched tables and of the tables two keys away, whose
// relationship field names a change to a touched table can alter.
func Load(ctx context.Context, db *sql.DB, source Source, d Dialect, touched []string) (Snapshot, error) {
	tables, err := source.GetTables(ctx, db, d.Schema)
	if err != nil {
		return Snapshot{}, err
	}
	snapshot := Snapshot{Schema: d.Schema, MySQL: d.MySQL, Tables: make(map[string]Table)}
	if snapshot.Keys, err = source.GetRelationships(ctx, db, d.Schema); err != nil {
		return Snapshot{}, err
	}
	wanted := withNeighbours(withNeighbours(setOf(touched), snapshot.Keys), snapshot.Keys)
	for _, info := range tables {
		snapshot.Schema = info.Schema
		if !wanted[info.Name] {
			continue
		}
		columns, err := source.GetColumns(ctx, db, d.Schema, info.Name)
		if err != nil {
			return Snapshot{}, err
		}
		snapshot.Tables[info.Name] = tableOf(info, columns)
	}
	if err := loadEnums(ctx, db, source, &snapshot); err != nil {
		return Snapshot{}, err
	}
	if snapshot.Schema != defaultSchema {
		snapshot.Profile = snapshot.Schema
	}
	return snapshot, nil
}

func setOf(names []string) map[string]bool {
	set := make(map[string]bool, len(names))
	for _, name := range names {
		set[name] = true
	}
	return set
}

// withNeighbours adds every table a key links to one already in tables.
func withNeighbours(tables map[string]bool, keys []schema.RelationshipInfo) map[string]bool {
	grown := maps.Clone(tables)
	for _, key := range keys {
		if tables[key.SourceTable] || tables[key.TargetTable] {
			grown[key.SourceTable], grown[key.TargetTable] = true, true
		}
	}
	return grown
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
