package postgres

import "context"

// OpenRoute says whether the project has an open job on the queue. One that was taken back will do nothing more, so it keeps
// nobody busy.
func (s *Store) OpenRoute(ctx context.Context, projectID string) (open bool, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM due_work WHERE kind = 'project' AND project_id = $1 AND NOT `+takenBack+`)`, projectID).Scan(&open)
	return open, err
}

// HeldRoute says whether staff hold the project's job. A hold stays when the customer takes the work back or asks for more: only
// staff let it go.
func (s *Store) HeldRoute(ctx context.Context, projectID string) (held bool, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM due_work WHERE kind = 'project' AND project_id = $1 AND on_hold)`, projectID).Scan(&held)
	return held, err
}
