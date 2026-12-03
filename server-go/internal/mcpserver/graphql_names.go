package mcpserver

import (
	"strings"

	"github.com/excalibase/provisioning-poc/internal/graphqlnames"
)

// rootFields are the GraphQL root fields the engine generates for one table;
// which of them a role sees depends on its permissions.
type rootFields = graphqlnames.RootFieldNames

// graphQLFields names a table's root fields; a view has no mutations.
func graphQLFields(schemaName, table string, view bool) rootFields {
	return graphqlnames.RootFields(schemaName, table, view)
}

// functionField is a tracked function's root field, from its schema.name key.
func functionField(key string) string {
	schemaName, name, _ := strings.Cut(key, ".")
	return lowerCamel(schemaName) + pascal(name)
}

func lowerCamel(name string) string { return graphqlnames.LowerCamel(name) }

func pascal(name string) string { return graphqlnames.Pascal(name) }
