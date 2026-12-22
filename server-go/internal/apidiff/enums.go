package apidiff

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/excalibase/provisioning-poc/internal/schema"
)

// enumSource is a catalogue that knows Postgres enum types and which
// columns use them. The plain introspector reports such a column only as
// USER-DEFINED, while the engine types it as a GraphQL enum of its labels.
type enumSource interface {
	enums(ctx context.Context, db *sql.DB, schemaName string) ([]enumUse, error)
}

// enumUse is one enum type with its labels and, when a column uses it, that column.
type enumUse struct {
	typeName              TypeName
	labels, table, column string
}

type postgresSource struct {
	*schema.Introspector
}

// PostgresSource is the Postgres catalogue, enum types included.
func PostgresSource(introspector *schema.Introspector) Source {
	return postgresSource{introspector}
}

const enumsQuery = `SELECT /* excalibase:platform */ n.nspname, t.typname, string_agg(e.enumlabel, ',' ORDER BY e.enumsortorder),
       coalesce(c.table_name, ''), coalesce(c.column_name, '')
FROM pg_type t
JOIN pg_namespace n ON n.oid = t.typnamespace
JOIN pg_enum e ON e.enumtypid = t.oid
LEFT JOIN information_schema.columns c
       ON c.udt_schema = n.nspname AND c.udt_name = t.typname AND c.table_schema = $1
WHERE n.nspname IN ($1, 'public') OR c.table_name IS NOT NULL
GROUP BY n.nspname, t.typname, c.table_name, c.column_name
ORDER BY n.nspname, t.typname, c.table_name, c.column_name`

func (postgresSource) enums(ctx context.Context, db *sql.DB, schemaName string) ([]enumUse, error) {
	rows, err := db.QueryContext(ctx, enumsQuery, schemaName)
	if err != nil {
		return nil, fmt.Errorf("query enums: %w", err)
	}
	defer rows.Close()
	var uses []enumUse
	for rows.Next() {
		var use enumUse
		if err := rows.Scan(&use.typeName.Schema, &use.typeName.Name, &use.labels, &use.table, &use.column); err != nil {
			return nil, fmt.Errorf("scan enum: %w", err)
		}
		uses = append(uses, use)
	}
	return uses, rows.Err()
}

// loadEnums marks the snapshot's enum columns and lists the enum types.
func loadEnums(ctx context.Context, db *sql.DB, source Source, snapshot *Snapshot) error {
	reader, ok := source.(enumSource)
	if !ok {
		return nil
	}
	uses, err := reader.enums(ctx, db, snapshot.Schema)
	if err != nil {
		return err
	}
	snapshot.Enums = make(map[TypeName]string, len(uses))
	for _, use := range uses {
		snapshot.Enums[use.typeName] = use.labels
		table, loaded := snapshot.Tables[use.table]
		if at, found := table.column(use.column); loaded && found {
			table.Columns[at].Udt, table.Columns[at].Labels = use.typeName.Name, use.labels
		}
	}
	return nil
}
