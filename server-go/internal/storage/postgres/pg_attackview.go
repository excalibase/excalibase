package postgres

import (
	"context"
	"fmt"

	"github.com/lib/pq"

	"github.com/excalibase/provisioning-poc/internal/attackview"
)

var _ attackview.Directory = (*AdminConsole)(nil)

// Every live database of each namespace: a namespace may hold several, and the
// attack view tells them apart by the cluster a flow or log line names.
const databasesByNamespaceSQL = `
	SELECT di.namespace, di.project_id, COALESCE(di.project_name, ''), di.org_id, COALESCE(o.name, ''), di.database_type = 'MYSQL'
	FROM database_instances di LEFT JOIN orgs o ON o.id = di.org_id
	WHERE di.namespace = ANY($1) AND di.status NOT IN ('DELETED', 'DELETING')
	ORDER BY di.namespace, di.created_at, di.project_id`

// DatabasesByNamespace names the database behind each project namespace the
// attack view saw; a namespace with no live database is absent from the answer.
func (a *AdminConsole) DatabasesByNamespace(ctx context.Context, namespaces []string) (map[string][]attackview.Database, error) {
	rows, err := a.db.QueryContext(ctx, databasesByNamespaceSQL, pq.Array(namespaces))
	if err != nil {
		return nil, fmt.Errorf("attack view databases: %w", err)
	}
	defer rows.Close()
	found := make(map[string][]attackview.Database, len(namespaces))
	for rows.Next() {
		var namespace string
		var database attackview.Database
		if err := rows.Scan(&namespace, &database.ProjectID, &database.Name, &database.OrgID, &database.OrgName, &database.MySQL); err != nil {
			return nil, fmt.Errorf("attack view databases: %w", err)
		}
		found[namespace] = append(found[namespace], database)
	}
	return found, rows.Err()
}
