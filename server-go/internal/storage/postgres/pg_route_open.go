package postgres

import "context"

const openRouteSQL = `SELECT EXISTS (SELECT 1 FROM due_work WHERE kind = 'project' AND project_id = $1 AND NOT EXISTS (SELECT 1 FROM database_instances i WHERE i.project_id = due_work.project_id AND i.state_since > due_work.said_at))`

// OpenRoute says whether the project has an open job on the queue. One that was taken back will do nothing more, so it keeps
// nobody busy.
func (s *Store) OpenRoute(ctx context.Context, projectID string) (open bool, err error) {
	err = s.db.QueryRowContext(ctx, openRouteSQL, projectID).Scan(&open)
	return open, err
}

// refusesDelete holds takenBack and storage.RestoreRoute word for word.
const refusesDelete = `SELECT EXISTS (SELECT 1 FROM due_work WHERE kind = 'project' AND project_id = $1
		AND (on_hold OR route = 'restore' AND NOT EXISTS (SELECT 1 FROM database_instances i WHERE i.project_id = due_work.project_id AND i.state_since > due_work.said_at)))`

// RefusesDelete says whether the project's open job keeps a delete away: staff hold it, or its database is being restored. A
// delete goes past every other one. A hold stays when the customer takes the work back or asks for more: only staff let it go.
func (s *Store) RefusesDelete(ctx context.Context, projectID string) (refuses bool, err error) {
	err = s.db.QueryRowContext(ctx, refusesDelete, projectID).Scan(&refuses)
	return refuses, err
}
