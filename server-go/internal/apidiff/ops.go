package apidiff

import (
	"slices"

	"github.com/excalibase/provisioning-poc/internal/schema"
)

type keyRow = schema.RelationshipInfo

// addedColumn marks a column no client has seen yet.
const addedColumn = "\x00added"

// Op is one schema change a statement makes. A target that does not exist is
// ignored: the database will refuse the statement with its own message.
type Op interface {
	apply(*state)
	// tables names the tables the op reads or changes.
	tables() []string
}

type (
	DropTable   struct{ Table string }
	RenameTable struct{ Table, NewName string }
	AddColumn   struct {
		Table  string
		Column Column
	}
	DropColumn    struct{ Table, Column string }
	RenameColumn  struct{ Table, Column, NewName string }
	SetColumnType struct {
		Table, Column, DataType, ElementType string
		// TypeSchema is the schema the type is qualified with, if any.
		TypeSchema string
	}
	SetNotNull     struct{ Table, Column string }
	DropDefault    struct{ Table, Column string }
	SetDefault     struct{ Table, Column string }
	RedefineColumn struct {
		Table, Column string
		Definition    Column
	}
	DropForeignKey struct{ Table, Constraint string }
	AddForeignKey  struct{ Table, Column, Constraint, TargetTable, TargetColumn string }
)

func (op DropTable) tables() []string      { return []string{op.Table} }
func (op RenameTable) tables() []string    { return []string{op.Table, op.NewName} }
func (op AddColumn) tables() []string      { return []string{op.Table} }
func (op DropColumn) tables() []string     { return []string{op.Table} }
func (op RenameColumn) tables() []string   { return []string{op.Table} }
func (op SetColumnType) tables() []string  { return []string{op.Table} }
func (op SetNotNull) tables() []string     { return []string{op.Table} }
func (op DropDefault) tables() []string    { return []string{op.Table} }
func (op SetDefault) tables() []string     { return []string{op.Table} }
func (op RedefineColumn) tables() []string { return []string{op.Table} }
func (op DropForeignKey) tables() []string { return []string{op.Table} }
func (op AddForeignKey) tables() []string  { return []string{op.Table, op.TargetTable} }

// state is a snapshot while ops are applied, with where each table and
// column came from, so a rename is told apart from a drop plus an add.
type state struct {
	snap         Snapshot
	tableOrigin  map[string]string            // current table -> name before
	columnOrigin map[string]map[string]string // current table -> current column -> name before
}

func newState(before Snapshot) *state {
	return &state{snap: before.clone(), tableOrigin: map[string]string{}, columnOrigin: map[string]map[string]string{}}
}

func (s *state) originOfTable(name string) string {
	if origin, ok := s.tableOrigin[name]; ok {
		return origin
	}
	return name
}

func (s *state) originOfColumn(table, column string) string {
	if origin, ok := s.columnOrigin[table][column]; ok {
		return origin
	}
	return column
}

func (s *state) setColumnOrigin(table, column, origin string) {
	if s.columnOrigin[table] == nil {
		s.columnOrigin[table] = map[string]string{}
	}
	s.columnOrigin[table][column] = origin
}

func (op DropTable) apply(s *state) {
	if _, ok := s.snap.Tables[op.Table]; !ok {
		return
	}
	delete(s.snap.Tables, op.Table)
	delete(s.tableOrigin, op.Table)
	delete(s.columnOrigin, op.Table)
	s.snap.Keys = slices.DeleteFunc(s.snap.Keys, func(k keyRow) bool {
		return k.SourceTable == op.Table || k.TargetTable == op.Table
	})
}

func (op RenameTable) apply(s *state) {
	table, ok := s.snap.Tables[op.Table]
	if !ok || op.NewName == op.Table {
		return
	}
	if _, taken := s.snap.Tables[op.NewName]; taken {
		return
	}
	delete(s.snap.Tables, op.Table)
	table.Name = op.NewName
	s.snap.Tables[op.NewName] = table
	s.tableOrigin[op.NewName] = s.originOfTable(op.Table)
	delete(s.tableOrigin, op.Table)
	s.columnOrigin[op.NewName] = s.columnOrigin[op.Table]
	delete(s.columnOrigin, op.Table)
	for at := range s.snap.Keys {
		if s.snap.Keys[at].SourceTable == op.Table {
			s.snap.Keys[at].SourceTable = op.NewName
		}
		if s.snap.Keys[at].TargetTable == op.Table {
			s.snap.Keys[at].TargetTable = op.NewName
		}
	}
}

func (op AddColumn) apply(s *state) {
	table, ok := s.snap.Tables[op.Table]
	if !ok {
		return
	}
	if _, exists := table.column(op.Column.Name); exists {
		return
	}
	table.Columns = append(table.Columns, op.Column)
	s.snap.Tables[op.Table] = table
	s.setColumnOrigin(op.Table, op.Column.Name, addedColumn)
}

func (op DropColumn) apply(s *state) {
	table, ok := s.snap.Tables[op.Table]
	if !ok {
		return
	}
	at, found := table.column(op.Column)
	if !found {
		return
	}
	table.Columns = slices.Delete(slices.Clone(table.Columns), at, at+1)
	s.snap.Tables[op.Table] = table
	delete(s.columnOrigin[op.Table], op.Column)
	dropped := constraintsUsing(s.snap.Keys, op.Table, op.Column)
	s.snap.Keys = slices.DeleteFunc(s.snap.Keys, func(k keyRow) bool {
		return dropped[k.SourceTable+"|"+k.ConstraintName]
	})
}

func (op RenameColumn) apply(s *state) {
	table, ok := s.snap.Tables[op.Table]
	if !ok || op.NewName == op.Column {
		return
	}
	at, found := table.column(op.Column)
	if !found {
		return
	}
	if _, taken := table.column(op.NewName); taken {
		return
	}
	table.Columns = slices.Clone(table.Columns)
	table.Columns[at].Name = op.NewName
	s.snap.Tables[op.Table] = table
	s.setColumnOrigin(op.Table, op.NewName, s.originOfColumn(op.Table, op.Column))
	delete(s.columnOrigin[op.Table], op.Column)
	for i := range s.snap.Keys {
		key := &s.snap.Keys[i]
		if key.SourceTable == op.Table && key.SourceColumn == op.Column {
			key.SourceColumn = op.NewName
		}
		if key.TargetTable == op.Table && key.TargetColumn == op.Column {
			key.TargetColumn = op.NewName
		}
	}
}

// apply retypes the column; a Postgres enum type is known by its schema and name.
func (op SetColumnType) apply(s *state) {
	labels, isEnum := s.snap.enumLabels(op.TypeSchema, op.DataType)
	s.editColumn(op.Table, op.Column, func(c *Column) {
		c.DataType, c.ElementType, c.Udt, c.Labels = op.DataType, op.ElementType, "", ""
		if isEnum && op.ElementType == "" {
			c.Udt, c.Labels = op.DataType, labels
		}
	})
}

func (op SetNotNull) apply(s *state) {
	s.editColumn(op.Table, op.Column, func(c *Column) { c.Nullable = false })
}

func (op AddForeignKey) apply(s *state) {
	s.snap.Keys = append(s.snap.Keys, keyRow{ConstraintName: op.Constraint, SourceTable: op.Table,
		SourceColumn: op.Column, TargetTable: op.TargetTable, TargetColumn: op.TargetColumn})
}

func (op DropForeignKey) apply(s *state) {
	s.snap.Keys = slices.DeleteFunc(s.snap.Keys, func(k keyRow) bool {
		return k.SourceTable == op.Table && k.ConstraintName == op.Constraint
	})
}

func (s *state) editColumn(table, column string, edit func(*Column)) {
	t, ok := s.snap.Tables[table]
	if !ok {
		return
	}
	at, found := t.column(column)
	if !found {
		return
	}
	t.Columns = slices.Clone(t.Columns)
	edit(&t.Columns[at])
	s.snap.Tables[table] = t
}

// constraintsUsing names the foreign keys (source table|constraint) that
// have the column on either end.
func constraintsUsing(keys []keyRow, table, column string) map[string]bool {
	hit := map[string]bool{}
	for _, key := range keys {
		if (key.SourceTable == table && key.SourceColumn == column) || (key.TargetTable == table && key.TargetColumn == column) {
			hit[key.SourceTable+"|"+key.ConstraintName] = true
		}
	}
	return hit
}

func (op DropDefault) apply(s *state) {
	s.editColumn(op.Table, op.Column, func(c *Column) { c.HasDefault = false })
}

func (op SetDefault) apply(s *state) {
	s.editColumn(op.Table, op.Column, func(c *Column) { c.HasDefault = true })
}

// apply renames the column when the definition names it differently, then
// takes the whole definition: MySQL's MODIFY and CHANGE restate everything.
func (op RedefineColumn) apply(s *state) {
	renamed := op.Definition.Name != op.Column
	if renamed {
		RenameColumn{Table: op.Table, Column: op.Column, NewName: op.Definition.Name}.apply(s)
	}
	name := op.Column
	if renamed {
		name = op.Definition.Name
	}
	s.editColumn(op.Table, name, func(c *Column) {
		c.DataType, c.ElementType = op.Definition.DataType, op.Definition.ElementType
		c.Nullable, c.HasDefault = op.Definition.Nullable, op.Definition.HasDefault
	})
}
