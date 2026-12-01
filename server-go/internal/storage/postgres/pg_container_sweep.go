package postgres

import (
	"context"
	"fmt"
)

// deleteMarkedContainerSQL removes one container the old binary's delete left
// marked DELETED. It is one statement: a reuse that locked the row first has
// already made it ACTIVE, so it is not deleted, and a sweep that won first makes
// the next insert mint a container. Never legacy_id, never a teardown status.
const deleteMarkedContainerSQL = `
DELETE FROM projects p
WHERE p.id = $1 AND p.status = 'DELETED'
  AND NOT EXISTS (SELECT 1 FROM apps a WHERE a.container_id = p.id)
  AND NOT EXISTS (SELECT 1 FROM sites s WHERE s.container_id = p.id)`

// SweepDeletedContainers removes marked containers that no app or site holds
// any more and returns how many it removed (EXC-764 R2).
func (s *Store) SweepDeletedContainers(ctx context.Context) (int, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id FROM projects WHERE status = 'DELETED' ORDER BY id`)
	if err != nil {
		return 0, fmt.Errorf("list marked containers: %w", err)
	}
	var marked []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close()
			return 0, fmt.Errorf("scan marked container: %w", err)
		}
		marked = append(marked, id)
	}
	if err := rows.Err(); err != nil {
		return 0, fmt.Errorf("list marked containers: %w", err)
	}
	removed := 0
	for _, id := range marked {
		result, err := s.db.ExecContext(ctx, deleteMarkedContainerSQL, id)
		if err != nil {
			return removed, fmt.Errorf("remove marked container %s: %w", id, err)
		}
		if affected, err := result.RowsAffected(); err == nil {
			removed += int(affected)
		}
	}
	return removed, nil
}
