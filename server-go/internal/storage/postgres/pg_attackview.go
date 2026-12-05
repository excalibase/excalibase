package postgres

import (
	"context"
	"fmt"
	"time"

	"github.com/lib/pq"

	"github.com/excalibase/provisioning-poc/internal/attackview"
)

var _ attackview.Directory = (*AdminConsole)(nil)

// Every live database of each namespace: a namespace may hold several, and the
// attack view tells them apart by the cluster a flow or log line names.
const databasesByNamespaceSQL = `
	SELECT di.namespace, di.project_id, COALESCE(di.project_name, ''), di.org_id, COALESCE(o.name, ''), di.database_type = 'MYSQL', di.documentdb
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
		if err := rows.Scan(&namespace, &database.ProjectID, &database.Name, &database.OrgID, &database.OrgName, &database.MySQL, &database.DocumentDB); err != nil {
			return nil, fmt.Errorf("attack view databases: %w", err)
		}
		found[namespace] = append(found[namespace], database)
	}
	return found, rows.Err()
}

// A public port is held by one endpoint row (unique index), so it names one database.
// The store keeps no time of assignment: updated_at moves with every change of the
// row (a port written or cleared, a public or TLS switch), so "not updated since the
// window began" proves the holder had the port throughout. A toggle inside the
// window makes the port unattributed, never credited to the wrong tenant.
const databasesByPortSQL = `
	SELECT e.port, di.project_id, COALESCE(di.project_name, ''), di.org_id, COALESCE(o.name, ''), di.database_type = 'MYSQL', di.documentdb
	FROM database_endpoints e
	JOIN database_instances di ON di.project_id = e.project_id
	LEFT JOIN orgs o ON o.id = di.org_id
	WHERE e.port = ANY($1) AND e.updated_at < $2 AND di.status NOT IN ('DELETED', 'DELETING')`

// DatabasesByPort names the database that holds each public port; a port nobody
// holds, or whose database is gone, is absent from the answer.
func (a *AdminConsole) DatabasesByPort(ctx context.Context, ports []int, heldSince time.Time) (map[int]attackview.Database, error) {
	wanted := make([]int64, len(ports))
	for i, port := range ports {
		wanted[i] = int64(port)
	}
	rows, err := a.db.QueryContext(ctx, databasesByPortSQL, pq.Array(wanted), heldSince)
	if err != nil {
		return nil, fmt.Errorf("attack view ports: %w", err)
	}
	defer rows.Close()
	found := make(map[int]attackview.Database, len(ports))
	for rows.Next() {
		var port int
		var database attackview.Database
		if err := rows.Scan(&port, &database.ProjectID, &database.Name, &database.OrgID, &database.OrgName, &database.MySQL, &database.DocumentDB); err != nil {
			return nil, fmt.Errorf("attack view ports: %w", err)
		}
		found[port] = database
	}
	return found, rows.Err()
}
