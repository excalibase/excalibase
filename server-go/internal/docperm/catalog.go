// Package docperm checks a permission against the collections a DocumentDB
// project declares, the way the engine's MongoDB module does when it builds the
// project's rules (PermissionTranslator, WriteTranslation, RowSecurity and
// Catalog in excalibase-graphql). The engine refuses a whole document at build
// time, so a permission it would refuse must never be saved: the project would
// answer 503 until someone found it. testdata/engine_cases.json is the shared
// contract: each case was replayed against the engine's translator when it was
// written, and must be again whenever the engine's rules change.
package docperm

import (
	"encoding/json"
	"fmt"
	"sort"
)

// Field kinds as a collection declares them.
const (
	kindString   = "string"
	kindObjectID = "objectId"
	kindInt      = "int"
	kindLong     = "long"
	kindDouble   = "double"
	kindBoolean  = "boolean"
	kindDatetime = "datetime"

	idField    = "id"
	mongoIDKey = "_id"
)

var fieldKinds = map[string]bool{kindString: true, kindObjectID: true, kindInt: true, kindLong: true,
	kindDouble: true, kindBoolean: true, kindDatetime: true}

// collection is one declared collection: its id kind, its scalar fields and
// the arrays of ids its relations read (columns a role may list, not rule on).
type collection struct {
	name         string
	idKind       string
	fields       map[string]string
	arrayColumns map[string]bool
}

// declares is the engine's CollectionDef.declares: the id, or a declared field.
func (c collection) declares(field string) bool {
	_, ok := c.fields[field]
	return field == idField || ok
}

func (c collection) kindOf(field string) string {
	if field == idField {
		return c.idKind
	}
	return c.fields[field]
}

// hasColumn is the engine's CollectionDef.hasColumn.
func (c collection) hasColumn(column string) bool {
	_, ok := c.fields[column]
	return ok || c.arrayColumns[column]
}

// Catalog is a project's declared collections and the database they live in.
type Catalog struct {
	database    string
	collections map[string]collection
}

type declaredCollection struct {
	Name      string                      `json:"name"`
	ID        *string                     `json:"id"`
	Fields    map[string]string           `json:"fields"`
	Relations map[string]declaredRelation `json:"relations"`
}

type declaredRelation struct {
	Field string `json:"field"`
	Array bool   `json:"array"`
}

// ParseCatalog reads a declaration the platform already validated (a JSON list
// of collections). database is the project's database: a permission names a
// collection as database.collection.
func ParseCatalog(database, declaration string) (*Catalog, error) {
	var declared []declaredCollection
	if err := json.Unmarshal([]byte(declaration), &declared); err != nil {
		return nil, fmt.Errorf("the declared collections are not a JSON list: %w", err)
	}
	catalog := &Catalog{database: database, collections: make(map[string]collection, len(declared))}
	for _, entry := range declared {
		parsed, err := parseCollection(entry)
		if err != nil {
			return nil, err
		}
		catalog.collections[parsed.name] = parsed
	}
	return catalog, nil
}

func parseCollection(entry declaredCollection) (collection, error) {
	parsed := collection{name: entry.Name, idKind: kindObjectID, fields: entry.Fields, arrayColumns: map[string]bool{}}
	if entry.ID != nil {
		parsed.idKind = *entry.ID
	}
	if !fieldKinds[parsed.idKind] {
		return collection{}, fmt.Errorf("collection %s: unknown id type %q", entry.Name, parsed.idKind)
	}
	for field, kind := range entry.Fields {
		if !fieldKinds[kind] {
			return collection{}, fmt.Errorf("collection %s: field %s has unknown type %q", entry.Name, field, kind)
		}
	}
	for _, relation := range entry.Relations {
		if relation.Array && relation.Field != "" {
			parsed.arrayColumns[relation.Field] = true
		}
	}
	return parsed, nil
}

// Names lists the declared collections, sorted.
func (c *Catalog) Names() []string {
	names := make([]string, 0, len(c.collections))
	for name := range c.collections {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}
