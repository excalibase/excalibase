package docperm

import (
	"encoding/json"
	"errors"
	"fmt"
)

const (
	keyFilter = "filter"
	keyCheck  = "check"

	undeclaredColumn = "column %q is not declared on %s"
	fieldProblem     = "%q: %w"
)

// permissionChecker walks one operation of a permission on one collection, in
// the order the engine's translators do, and says why it would be refused.
type permissionChecker struct {
	def    collection
	fields map[string]json.RawMessage
}

// refusal is empty when the engine accepts the operation.
func (p permissionChecker) refusal(operation string) string {
	var err error
	switch operation {
	case "select":
		err = p.selectPermission()
	case "insert":
		err = p.insertPermission()
	case "update":
		err = p.updatePermission()
	case "delete":
		err = p.expressionFor(keyFilter)
	default:
		err = fmt.Errorf("operation %q is not select, insert, update or delete", operation)
	}
	if err != nil {
		return err.Error()
	}
	return ""
}

// hasLimit is a row limit that is not null: the engine cannot enforce one on MongoDB.
func (p permissionChecker) hasLimit() bool {
	limit, present := p.fields["limit"]
	return present && !isNull(limit)
}

func (p permissionChecker) selectPermission() error {
	if p.hasLimit() {
		return errors.New("a row limit per role cannot be enforced on MongoDB yet")
	}
	if err := p.selectColumns(); err != nil {
		return err
	}
	return p.expressionFor(keyFilter)
}

func (p permissionChecker) insertPermission() error {
	if err := p.writeColumns(true); err != nil {
		return err
	}
	if err := p.presets(); err != nil {
		return err
	}
	return p.expressionFor(keyCheck)
}

func (p permissionChecker) updatePermission() error {
	if err := p.writeColumns(false); err != nil {
		return err
	}
	if err := p.presets(); err != nil {
		return err
	}
	if err := p.expressionFor(keyFilter); err != nil {
		return err
	}
	return p.expressionFor(keyCheck)
}

// columnNames reads a "columns" value: nil for "*", else the list.
func (p permissionChecker) columnNames() (names []string, all bool, err error) {
	raw, present := p.fields["columns"]
	if !present {
		return nil, false, errors.New(`columns must be "*" or an array of column names`)
	}
	var star string
	if json.Unmarshal(raw, &star) == nil && star == "*" {
		return nil, true, nil
	}
	if json.Unmarshal(raw, &names) != nil || names == nil {
		return nil, false, errors.New(`columns must be "*" or an array of column names`)
	}
	return names, false, nil
}

// selectColumns is PermissionTranslator.hiddenColumns: every name declared, and
// the id among them, because every request needs it.
func (p permissionChecker) selectColumns() error {
	names, all, err := p.columnNames()
	if err != nil || all {
		return err
	}
	hasID := false
	for _, name := range names {
		if !p.def.declares(name) && !p.def.hasColumn(name) && name != mongoIDKey {
			return fmt.Errorf(undeclaredColumn, name, p.def.name)
		}
		hasID = hasID || name == idField || name == mongoIDKey
	}
	if !hasID {
		return errors.New("the column list must include id, which every request needs")
	}
	return nil
}

// writeColumns is WriteTranslation.columns: declared fields, and the id only
// on insert, because a stored id never changes.
func (p permissionChecker) writeColumns(idAllowed bool) error {
	names, all, err := p.columnNames()
	if err != nil || all {
		return err
	}
	for _, name := range names {
		field := name
		if name == mongoIDKey {
			field = idField
		}
		if !p.def.declares(field) {
			return fmt.Errorf(undeclaredColumn, name, p.def.name)
		}
		if field == idField && !idAllowed {
			return fmt.Errorf("the id of a stored document cannot be updated: remove %q from the columns", name)
		}
	}
	return nil
}

// presets is WriteTranslation.presets: declared scalar fields, never the id,
// each a value of the field's type or a session variable.
func (p permissionChecker) presets() error {
	raw, present := p.fields["set"]
	if !present {
		return nil
	}
	set, err := decodeObject(raw)
	if err != nil {
		return errors.New("set must be an object")
	}
	for _, field := range sortedKeys(set) {
		kind, declared := p.def.fields[field]
		if !declared {
			return fmt.Errorf("a preset on %q, which %s does not declare as a field (the id cannot be preset)", field, p.def.name)
		}
		if err := presetValue(kind, field, set[field]); err != nil {
			return err
		}
	}
	return nil
}

func presetValue(kind, field string, raw json.RawMessage) error {
	value, err := decodeValue(raw)
	if err != nil {
		return fmt.Errorf("the preset on %q is not a value", field)
	}
	if isSessionVariable(value) {
		return nil
	}
	return literalFor(kind, field, value)
}

// literalFor is scalar() then the codec: the value has the declared type and
// can be stored.
func literalFor(kind, field string, literal any) error {
	text, err := scalarText(kind, literal)
	if err != nil {
		return fmt.Errorf(fieldProblem, field, err)
	}
	if !validForKind(kind, text) {
		return fmt.Errorf("the value on %q is not a valid %s", field, kind)
	}
	return nil
}

func isSessionVariable(value any) bool {
	text, isText := value.(string)
	return isText && looksLikeSessionVariable(text)
}

func isNull(raw json.RawMessage) bool {
	return string(raw) == "null"
}
