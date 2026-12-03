package graphqlnames

import "strings"

// RootFieldNames are the GraphQL root fields the engine generates for one
// table (excalibase-graphql NamingUtils.fieldNameOf/typeNameOf with the
// schema-qualified key, GraphqlConstants for the suffixes).
type RootFieldNames struct {
	Type         string `json:"type"`
	Query        string `json:"query"`
	Connection   string `json:"connection"`
	Aggregate    string `json:"aggregate"`
	Subscription string `json:"subscription"`
	Insert       string `json:"insert,omitempty"`
	InsertMany   string `json:"insertMany,omitempty"`
	Update       string `json:"update,omitempty"`
	Delete       string `json:"delete,omitempty"`
}

// RootFields names a table's root fields; a view has no mutations.
func RootFields(schemaName, table string, view bool) RootFieldNames {
	field := LowerCamel(schemaName) + Pascal(table)
	typeName := Pascal(schemaName) + Pascal(table)
	fields := RootFieldNames{
		Type: typeName, Query: field, Connection: field + "Connection",
		Aggregate: field + "Aggregate", Subscription: field + "Changes",
	}
	if !view {
		fields.Insert, fields.InsertMany = "create"+typeName, "createMany"+typeName
		fields.Update, fields.Delete = "update"+typeName, "delete"+typeName
	}
	return fields
}

var (
	exactIntegers = map[string]bool{"bigint": true, "int8": true, "bigserial": true, "serial8": true}
	exactDecimals = map[string]bool{"numeric": true, "decimal": true}
)

// ScalarType is the GraphQL type the engine gives a column of dbType
// (TypeMapping.mapColumnInputType, quirks included: it matches on substrings,
// in this order). An array column is a list of its element's scalar.
// Enum-backed columns get an enum type the engine names from the database,
// which this cannot see; callers compare them as they come.
func ScalarType(dbType, elementType string) string {
	dbType = baseType(dbType)
	if dbType == "" {
		return "String"
	}
	if strings.EqualFold(dbType, "ARRAY") {
		return "[" + scalar(elementType) + "]"
	}
	if strings.HasPrefix(dbType, "_") {
		return "[" + scalar(dbType[1:]) + "]"
	}
	if strings.HasSuffix(dbType, "[]") {
		return "[" + scalar(strings.TrimSuffix(dbType, "[]")) + "]"
	}
	return scalar(dbType)
}

// baseType drops what a type is declared with that the catalogs do not repeat:
// its size, as in numeric(12,2), and MySQL's signedness.
func baseType(dbType string) string {
	if open := strings.Index(dbType, "("); open >= 0 {
		rest := ""
		if closing := strings.Index(dbType, ")"); closing > open {
			rest = dbType[closing+1:]
		}
		dbType = dbType[:open] + rest
	}
	for _, word := range []string{" unsigned", " signed", " zerofill"} {
		dbType = strings.ReplaceAll(strings.ToLower(dbType), word, "")
	}
	return strings.TrimSpace(dbType)
}

func scalar(dbType string) string {
	kind := strings.ToLower(baseType(dbType))
	switch {
	case exactIntegers[kind]:
		return "BigInteger"
	case exactDecimals[kind]:
		return "BigDecimal"
	case strings.Contains(kind, "int"):
		return "Int"
	case containsAny(kind, "float", "double", "numeric", "decimal", "real"):
		return "Float"
	case strings.Contains(kind, "bool"):
		return "Boolean"
	case kind == "json" || kind == "jsonb":
		return "JSON"
	}
	return "String"
}

func containsAny(text string, parts ...string) bool {
	for _, part := range parts {
		if strings.Contains(text, part) {
			return true
		}
	}
	return false
}

// MySQLScalarType is ScalarType for a MySQL column_type: the engine reads
// tinyint(1) as Boolean and an enum as a GraphQL enum of its labels, which is
// returned here as "enum(...)" so a change of labels shows as a change of type.
func MySQLScalarType(columnType string) string {
	declared := strings.ToLower(strings.TrimSpace(columnType))
	switch {
	case strings.HasPrefix(declared, "tinyint(1)"):
		return "Boolean"
	case strings.HasPrefix(declared, "enum("):
		return declared
	}
	return ScalarType(columnType, "")
}

// EnumType is how a Postgres enum column compares: by its type's name and labels.
func EnumType(udt, labels string) string { return "enum " + udt + "(" + labels + ")" }
