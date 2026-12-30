package postgres

import (
	"context"
	"fmt"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/lib/pq"
)

// FindByOrgs is FindAll narrowed to the databases of the given orgs, oldest first, so a list a person looks at keeps its
// order when a database changes its status.
func (s *Store) FindByOrgs(ctx context.Context, orgIDs []string) ([]*domain.DatabaseInstance, error) {
	rows, err := s.db.QueryContext(ctx, findAllInstancesSQL+` WHERE org_id = ANY($1) ORDER BY created_at, project_id`, pq.Array(orgIDs))
	if err != nil {
		return nil, fmt.Errorf("list databases of orgs: %w", err)
	}
	defer rows.Close()

	result := make([]*domain.DatabaseInstance, 0)
	for rows.Next() {
		inst, err := scanInstanceFrom(rows)
		if err != nil {
			return nil, err
		}
		result = append(result, inst)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate databases of orgs: %w", err)
	}
	rows.Close()
	return storage.ServableInstances(result, &s.infraNames), nil
}
