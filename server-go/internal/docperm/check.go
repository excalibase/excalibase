package docperm

import (
	"encoding/json"
	"fmt"
	"strings"
)

// RuleError is a permission the engine would refuse when it builds the
// project's rules.
type RuleError struct {
	// Table is the permission's table key, database.collection.
	Table string
	// Collection is the collection the permission names.
	Collection string
	Role       string
	Operation  string
	Reason     string
}

func (e *RuleError) Error() string {
	where := fmt.Sprintf("the %s permission on collection %q", e.Operation, e.Collection)
	if e.Role != "" {
		where += " for role " + e.Role
	}
	return where + ": " + e.Reason
}

// Check refuses a normalized permission (one operation of one table and role)
// that the engine would refuse. table is database.collection.
func (c *Catalog) Check(table, role, operation string, definition json.RawMessage) error {
	name, err := c.collectionName(table)
	refuse := func(reason string) error {
		return &RuleError{Table: table, Collection: name, Role: role, Operation: operation, Reason: reason}
	}
	if err != nil {
		return refuse(err.Error())
	}
	def, declared := c.collections[name]
	if !declared {
		return refuse(fmt.Sprintf("%s is not a declared collection (declared: %s)", name, c.declaredList()))
	}
	fields, err := decodeObject(definition)
	if err != nil {
		return refuse(err.Error())
	}
	checker := permissionChecker{def: def, fields: fields}
	if reason := checker.refusal(operation); reason != "" {
		return refuse(reason)
	}
	return nil
}

func (c *Catalog) declaredList() string {
	if len(c.collections) == 0 {
		return "none"
	}
	return strings.Join(c.Names(), ", ")
}

// collectionName is PermissionTranslator.collection: the part after the
// project's database name.
func (c *Catalog) collectionName(table string) (string, error) {
	schema, name, found := strings.Cut(table, ".")
	if !found {
		schema, name = "", table
	}
	if schema != c.database {
		return name, fmt.Errorf("a DocumentDB collection is named %s.<collection>, not %s", c.database, table)
	}
	return name, nil
}
