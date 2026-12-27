package schema

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// RowPolicyNote says a table's row policies can hide its rows from the login
// Studio and the APIs use. SQL, which opens every row to that login, is offered
// only while neither the table nor one it is a partition of has a policy: any
// there is says who may see what.
type RowPolicyNote struct {
	Login string `json:"login"`
	SQL   string `json:"sql,omitempty"`
}

// hiddenRowsQuery answers the current login's name, and whether the table or a
// partitioned table above it has a policy, when row security applies to it on a table the database's owner holds (a table made over the owner's
// own connection) and no policy lets that login read every row.
const hiddenRowsQuery = `SELECT /* excalibase:platform */ current_user,
  EXISTS (SELECT 1 FROM pg_catalog.pg_policy p WHERE p.polrelid = c.oid
    OR p.polrelid IN (SELECT a.relid FROM pg_catalog.pg_partition_ancestors(c.oid) a))
FROM pg_catalog.pg_class c
JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
JOIN pg_catalog.pg_database d ON d.datname = current_database()
WHERE n.nspname = $1 AND c.relname = $2 AND c.relkind IN ('r', 'p')
  AND c.relowner = d.datdba AND pg_catalog.row_security_active(c.oid)
  AND NOT EXISTS (SELECT 1 FROM pg_catalog.pg_policy p
    WHERE p.polrelid = c.oid AND p.polpermissive AND p.polcmd IN ('r', '*')
      AND pg_catalog.pg_get_expr(p.polqual, p.polrelid) = 'true'
      AND EXISTS (SELECT 1 FROM unnest(p.polroles) AS r(id) WHERE r.id = 0 OR pg_catalog.pg_has_role(r.id, 'USAGE')))`

// hiddenRows is nil unless an empty answer may be a row policy's doing.
func hiddenRows(ctx context.Context, db *sql.DB, schema, table string) (*RowPolicyNote, error) {
	var login string
	var hasPolicy bool
	err := db.QueryRowContext(ctx, hiddenRowsQuery, schema, table).Scan(&login, &hasPolicy)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read row security: %w", err)
	}
	note := &RowPolicyNote{Login: login}
	if !hasPolicy {
		note.SQL = fmt.Sprintf("CREATE POLICY studio_and_api_read ON %s.%s FOR SELECT TO %s USING (true);",
			QuoteIdent(schema), QuoteIdent(table), QuoteIdent(login))
	}
	return note, nil
}
