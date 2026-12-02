package apidiff

import (
	"fmt"
	"strings"

	"github.com/excalibase/provisioning-poc/internal/graphqlnames"
)

var allMethods = []string{"GET", "POST", "PATCH", "PUT", "DELETE"}

// rest is one endpoint line; the profile header says which schema it is in.
func rest(snap Snapshot, line string) string {
	if snap.Profile == "" {
		return line
	}
	return line + " (Accept-Profile: " + snap.Profile + ")"
}

func restPath(table string) string { return "/api/v1/" + table }

func tableGone(snap Snapshot, table Table, renamedTo string) Finding {
	names := graphqlnames.RootFields(snap.Schema, table.Name, table.View)
	graphql := []string{"Query." + names.Query, "Query." + names.Connection, "Query." + names.Aggregate,
		"Subscription." + names.Subscription, "type " + names.Type}
	methods := []string{"GET"}
	if !table.View {
		graphql = append(graphql, "Mutation."+names.Insert, "Mutation."+names.InsertMany,
			"Mutation."+names.Update, "Mutation."+names.Delete)
		methods = allMethods
	}
	endpoints := make([]string, 0, len(methods))
	for _, method := range methods {
		endpoints = append(endpoints, rest(snap, method+" "+restPath(table.Name)))
	}
	finding := Finding{Kind: KindTableDropped, Table: table.Name, GraphQL: graphql, REST: endpoints,
		Summary: fmt.Sprintf("Table %s is dropped: its GraphQL fields and REST endpoints stop working.", table.Name)}
	if renamedTo != "" {
		finding.Kind, finding.RenamedTo = KindTableRenamed, renamedTo
		finding.Summary = fmt.Sprintf("Table %s is renamed to %s: clients that use the old name stop working.", table.Name, renamedTo)
	}
	return finding
}

// columnUses lists where clients name a column: the type, filters, ordering and inputs.
func columnUses(snap Snapshot, table Table, column string) (graphql, endpoints []string) {
	typeName := graphqlnames.RootFields(snap.Schema, table.Name, table.View).Type
	path := restPath(table.Name)
	graphql = []string{typeName + "." + column, typeName + "WhereInput." + column, typeName + "OrderByInput." + column}
	endpoints = []string{"GET " + path + "?select=" + column, "GET " + path + "?" + column + "=eq.<value>", "GET " + path + "?order=" + column}
	if !table.View {
		graphql = append(graphql, typeName+"CreateInput."+column, typeName+"UpdateInput."+column)
		endpoints = append(endpoints, "POST "+path+" body "+column, "PATCH "+path+" body "+column, "PUT "+path+" body "+column)
	}
	for at := range endpoints {
		endpoints[at] = rest(snap, endpoints[at])
	}
	return graphql, endpoints
}

func columnGone(snap Snapshot, table Table, column, renamedTo string) Finding {
	graphql, endpoints := columnUses(snap, table, column)
	finding := Finding{Kind: KindColumnDropped, Table: table.Name, Column: column, GraphQL: graphql, REST: endpoints,
		Summary: fmt.Sprintf("Column %s.%s is dropped: clients that select, filter, sort or write it stop working.", table.Name, column)}
	if renamedTo != "" {
		finding.Kind, finding.RenamedTo = KindColumnRenamed, renamedTo
		finding.Summary = fmt.Sprintf("Column %s.%s is renamed to %s: clients that use the old name stop working.", table.Name, column, renamedTo)
	}
	return finding
}

// restKind is the JSON value a scalar travels as over REST.
func restKind(graphqlType string) string {
	switch strings.Trim(graphqlType, "[]") {
	case "Int", "Float":
		return "number"
	case "Boolean":
		return "boolean"
	case "JSON":
		return "json"
	}
	return "string"
}

func typeChanged(snap Snapshot, table Table, column, from, to string) Finding {
	typeName := graphqlnames.RootFields(snap.Schema, table.Name, table.View).Type
	graphql := []string{fmt.Sprintf("%s.%s: %s -> %s", typeName, column, from, to),
		fmt.Sprintf("%sWhereInput.%s: %s -> %s", typeName, column, from, to)}
	if !table.View {
		graphql = append(graphql, fmt.Sprintf("%sCreateInput.%s: %s -> %s", typeName, column, from, to),
			fmt.Sprintf("%sUpdateInput.%s: %s -> %s", typeName, column, from, to))
	}
	var endpoints []string
	if before, after := restKind(from), restKind(to); before != after || strings.HasPrefix(from, "[") != strings.HasPrefix(to, "[") {
		endpoints = append(endpoints, rest(snap, fmt.Sprintf("GET %s: %s is a %s today and becomes a %s", restPath(table.Name), column, before, after)))
	}
	return Finding{Kind: KindTypeChanged, Table: table.Name, Column: column, From: from, To: to, GraphQL: graphql, REST: endpoints,
		Summary: fmt.Sprintf("Column %s.%s changes GraphQL type from %s to %s.", table.Name, column, from, to)}
}

func notNullAdded(snap Snapshot, table Table, column, why string) Finding {
	return requiredInput(snap, table, column, KindNotNullAdded,
		fmt.Sprintf("Column %s.%s is %s with no default: inserts that leave it out or send null will fail.", table.Name, column, why))
}

func defaultDropped(snap Snapshot, table Table, column string) Finding {
	return requiredInput(snap, table, column, KindDefaultDropped,
		fmt.Sprintf("Column %s.%s loses its default and is NOT NULL: inserts that leave it out will fail.", table.Name, column))
}

func requiredInput(snap Snapshot, table Table, column, kind, summary string) Finding {
	names := graphqlnames.RootFields(snap.Schema, table.Name, table.View)
	path := restPath(table.Name)
	return Finding{Kind: kind, Table: table.Name, Column: column, Summary: summary,
		GraphQL: []string{
			fmt.Sprintf("Mutation.%s: input.%s is now required", names.Insert, column),
			fmt.Sprintf("Mutation.%s: inputs[].%s is now required", names.InsertMany, column)},
		REST: []string{
			rest(snap, fmt.Sprintf("POST %s body %s is now required", path, column)),
			rest(snap, fmt.Sprintf("PUT %s body %s is now required", path, column))},
	}
}

func relationRemoved(snap Snapshot, table Table, field graphqlnames.Relationship, name string) Finding {
	names := graphqlnames.RootFields(snap.Schema, table.Name, table.View)
	graphql := []string{names.Type + "." + name}
	if field.Kind == "array" {
		graphql = append(graphql, names.Type+"."+name+"Aggregate")
	}
	if !table.View {
		graphql = append(graphql, names.Type+"CreateInput."+name)
	}
	return Finding{Kind: KindRelationRemoved, Table: table.Name, Field: name, GraphQL: graphql,
		REST:    []string{rest(snap, fmt.Sprintf("GET %s?select=*,%s(*)", restPath(table.Name), field.Table))},
		Summary: fmt.Sprintf("The link from %s to %s (field %s) is removed: queries that follow it stop working.", table.Name, field.Table, name)}
}
