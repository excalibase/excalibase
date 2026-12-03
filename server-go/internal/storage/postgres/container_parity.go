package postgres

import (
	"context"
	"fmt"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// containerParitySQL counts where the previous binary's writes and the
// projects table disagree (EXC-764 R1). Containers marked DELETED are leftovers
// the runbook covers, not drift. A container holding more than one database, or one the API made
// (native), is not mirrored from any single database, so it is not compared.
const containerParitySQL = `
SELECT
  (SELECT count(*) FROM container_sync_errors WHERE resolved_at IS NULL),
  (SELECT count(*) FROM database_instances WHERE container_id IS NULL),
  (SELECT count(*) FROM database_instances d
    WHERE d.container_id IS NOT NULL AND NOT EXISTS (SELECT 1 FROM projects p WHERE p.id = d.container_id)),
  (SELECT count(*) FROM database_instances d JOIN projects p ON p.id = d.container_id
    WHERE p.status <> 'DELETED' AND NOT p.native
      AND (SELECT count(*) FROM database_instances o WHERE o.container_id = d.container_id) = 1
      AND (p.org_id IS DISTINCT FROM d.org_id
        OR p.owner_id IS DISTINCT FROM d.owner_id
        OR p.name IS DISTINCT FROM coalesce(d.project_name, '')
        OR p.namespace IS DISTINCT FROM d.namespace
        OR p.status IS DISTINCT FROM container_status_of(d.status)
        OR p.deletion_scheduled_at IS DISTINCT FROM d.deletion_scheduled_at
        OR p.deletion_due_at IS DISTINCT FROM d.deletion_due_at)),
  container_table_gaps()`

// ContainerParity counts where database rows and their containers disagree.
func (s *Store) ContainerParity(ctx context.Context) (domain.ContainerParity, error) {
	var parity domain.ContainerParity
	err := s.db.QueryRowContext(ctx, containerParitySQL).
		Scan(&parity.UnresolvedErrors, &parity.MissingContainerID, &parity.DanglingContainerID, &parity.Drift, &parity.ContainerTableGaps)
	if err != nil {
		return domain.ContainerParity{}, fmt.Errorf("container parity: %w", err)
	}
	return parity, nil
}
