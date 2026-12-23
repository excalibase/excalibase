package postgres

import (
	"context"
	"fmt"

	"github.com/lib/pq"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

var stuckStatuses = append([]string{domain.StatusProvisioning, string(domain.StatusRestoring)}, deletionStatuses...)

// OldestStateAges is, for each state a database can be stuck in, the age in seconds of the one that has
// been in it longest, on the database's clock. A state no database is in has no entry (EXC-1177).
func (s *Store) OldestStateAges(ctx context.Context) (map[string]float64, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT database_instance_state(status, current_step, kind), EXTRACT(EPOCH FROM now() - MIN(state_since))
		FROM database_instances
		WHERE status = ANY($1)
		GROUP BY 1`, pq.Array(stuckStatuses))
	if err != nil {
		return nil, fmt.Errorf("read project state ages: %w", err)
	}
	defer rows.Close()
	ages := map[string]float64{}
	for rows.Next() {
		var state string
		var age float64
		if err := rows.Scan(&state, &age); err != nil {
			return nil, fmt.Errorf("read a project state age: %w", err)
		}
		ages[state] = age
	}
	return ages, rows.Err()
}
