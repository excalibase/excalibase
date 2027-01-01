package postgres

import "context"

// OpenRoute says whether the project has an open job on the queue.
func (s *Store) OpenRoute(ctx context.Context, projectID string) (open bool, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM due_work WHERE kind = 'project' AND project_id = $1)`, projectID).Scan(&open)
	return open, err
}
