// Package apidiff says which GraphQL fields and REST endpoints a schema
// change would break, from the names and types the engine really generates
// (package graphqlnames). It is advisory: it never touches the database and
// never blocks the change.
package apidiff

import (
	"maps"
	"slices"

	"github.com/excalibase/provisioning-poc/internal/graphqlnames"
	"github.com/excalibase/provisioning-poc/internal/schema"
)

// Column is what the API generation depends on for one column.
type Column struct {
	Name        string
	DataType    string
	ElementType string
	// Udt and Labels are a Postgres enum column's type name and its labels.
	Udt, Labels string
	Nullable    bool
	HasDefault  bool
}

// Table is a table or view and its columns.
type Table struct {
	Name    string
	View    bool
	Columns []Column
}

// Snapshot is one schema as the engine sees it. Profile is the schema's name
// when REST needs a profile header to reach it, else empty. Project is the
// id the engine serves REST under.
type Snapshot struct {
	Schema  string
	Profile string
	Project string
	// MySQL says DataType holds MySQL's column_type.
	MySQL  bool
	Tables map[string]Table
	Keys   []schema.RelationshipInfo
	// Enums maps each Postgres enum type a column may take to its labels.
	Enums map[TypeName]string
}

// TypeName is a Postgres type's schema and name.
type TypeName struct {
	Schema, Name string
}

// enumLabels finds the enum type a retype names: a qualified name in its own
// schema, a bare one in the snapshot's schema and then in public, the schema
// Postgres' default search path reaches.
func (s Snapshot) enumLabels(schema, name string) (string, bool) {
	searched := []string{schema}
	if schema == "" {
		searched = []string{s.Schema, defaultSchema}
	}
	for _, in := range searched {
		if labels, found := s.Enums[TypeName{Schema: in, Name: name}]; found {
			return labels, true
		}
	}
	return "", false
}

// clone copies everything an Op may change, so a snapshot is never mutated.
func (s Snapshot) clone() Snapshot {
	tables := make(map[string]Table, len(s.Tables))
	for name, table := range s.Tables {
		table.Columns = slices.Clone(table.Columns)
		tables[name] = table
	}
	s.Tables = tables
	s.Keys = slices.Clone(s.Keys)
	return s
}

func (s Snapshot) columnNames() map[string][]string {
	names := make(map[string][]string, len(s.Tables))
	for name, table := range s.Tables {
		for _, column := range table.Columns {
			names[name] = append(names[name], column.Name)
		}
		if names[name] == nil {
			names[name] = []string{}
		}
	}
	return names
}

func (t Table) column(name string) (int, bool) {
	at := slices.IndexFunc(t.Columns, func(c Column) bool { return c.Name == name })
	return at, at >= 0
}

func sortedNames[V any](m map[string]V) []string {
	return slices.Sorted(maps.Keys(m))
}

// graphqlType is the GraphQL type the engine gives the column.
func (s Snapshot) graphqlType(column Column) string {
	switch {
	case s.MySQL:
		return graphqlnames.MySQLScalarType(column.DataType)
	case column.Udt != "":
		return graphqlnames.EnumType(column.Udt, column.Labels)
	}
	return graphqlnames.ScalarType(column.DataType, column.ElementType)
}
