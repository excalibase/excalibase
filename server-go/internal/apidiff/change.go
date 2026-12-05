package apidiff

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// The structured changes Studio's table and column editors and MCP tools can ask about before they make
// them. Each is written as the one SQL statement it would run, so the same reader and the same checks
// answer for a structured change as for a script, and statement n of the answer is change n.
const (
	ChangeDropTable     = "drop_table"
	ChangeRenameTable   = "rename_table"
	ChangeDropColumn    = "drop_column"
	ChangeRenameColumn  = "rename_column"
	ChangeSetColumnType = "set_column_type"
	ChangeSetNotNull    = "set_not_null"
	ChangeDropDefault   = "drop_default"
)

// Limits that keep a request cheap and its answer small.
const (
	MaxChanges    = 100
	maxNameLength = 128
)

// Change is one schema change a caller is about to make.
type Change struct {
	Op       string `json:"op"`
	Table    string `json:"table"`
	Column   string `json:"column,omitempty"`
	NewName  string `json:"newName,omitempty"`
	DataType string `json:"dataType,omitempty"`
}

// ErrInvalidChange is a change that cannot be written as a statement; the message says which and why.
var ErrInvalidChange = errors.New("invalid schema change")

// sqlType is a type as written in SQL: words, an optional length or precision, array brackets.
var sqlType = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]*( [A-Za-z][A-Za-z0-9_]*)*(\(\d{1,4}(, ?\d{1,4})?\))?( [A-Za-z][A-Za-z0-9_]*)*(\[\])*$`)

// needsFullDefinition are the changes MySQL can only make by restating the whole column.
var needsFullDefinition = map[string]bool{ChangeSetColumnType: true, ChangeSetNotNull: true, ChangeDropDefault: true}

// Script writes the changes as one SQL statement each, names quoted for the dialect, so what the reader
// sees is what a caller meant: a name can hold any character and still be one name.
func Script(changes []Change, d Dialect) (string, error) {
	if len(changes) == 0 || len(changes) > MaxChanges {
		return "", fmt.Errorf("%w: send between 1 and %d changes", ErrInvalidChange, MaxChanges)
	}
	statements := make([]string, 0, len(changes))
	for i, change := range changes {
		statement, err := statementOf(change, d)
		if err != nil {
			return "", fmt.Errorf("%w: change %d: %s", ErrInvalidChange, i+1, err)
		}
		statements = append(statements, statement)
	}
	return strings.Join(statements, ";\n"), nil
}

func statementOf(change Change, d Dialect) (string, error) {
	quote := quoter(d)
	table, err := name(change.Table, "table", quote)
	if err != nil {
		return "", err
	}
	if change.Op == ChangeDropTable {
		return "DROP TABLE " + table, nil
	}
	if d.MySQL && needsFullDefinition[change.Op] {
		return "", fmt.Errorf("%s needs the whole column definition on MySQL", change.Op)
	}
	alter := "ALTER TABLE " + table + " "
	if change.Op == ChangeRenameTable {
		to, err := name(change.NewName, "newName", quote)
		return alter + "RENAME TO " + to, err
	}
	column, err := name(change.Column, "column", quote)
	if err != nil {
		return "", err
	}
	return columnStatement(change, alter, column, quote)
}

func columnStatement(change Change, alter, column string, quote func(string) string) (string, error) {
	switch change.Op {
	case ChangeDropColumn:
		return alter + "DROP COLUMN " + column, nil
	case ChangeRenameColumn:
		to, err := name(change.NewName, "newName", quote)
		return alter + "RENAME COLUMN " + column + " TO " + to, err
	case ChangeSetColumnType:
		if !sqlType.MatchString(change.DataType) {
			return "", errors.New("dataType must be a plain SQL type such as integer, numeric(10,2) or text[]")
		}
		return alter + "ALTER COLUMN " + column + " TYPE " + change.DataType, nil
	case ChangeSetNotNull:
		return alter + "ALTER COLUMN " + column + " SET NOT NULL", nil
	case ChangeDropDefault:
		return alter + "ALTER COLUMN " + column + " DROP DEFAULT", nil
	}
	return "", fmt.Errorf("unknown op %q", change.Op)
}

func quoter(d Dialect) func(string) string {
	if d.MySQL {
		return func(s string) string { return "`" + strings.ReplaceAll(s, "`", "``") + "`" }
	}
	return func(s string) string { return `"` + strings.ReplaceAll(s, `"`, `""`) + `"` }
}

// name is an identifier ready to write, or why it cannot be.
func name(value, what string, quote func(string) string) (string, error) {
	switch {
	case value == "":
		return "", fmt.Errorf("%s is required", what)
	case len(value) > maxNameLength:
		return "", fmt.Errorf("%s is longer than %d bytes", what, maxNameLength)
	case strings.ContainsAny(value, "\x00\r\n"):
		return "", fmt.Errorf("%s holds a control character", what)
	}
	return quote(value), nil
}
