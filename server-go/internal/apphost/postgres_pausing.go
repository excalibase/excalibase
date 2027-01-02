package apphost

import "fmt"

var _ PausingLister = (*PostgresAppStore)(nil)

// PausingLister names the apps whose stop has begun and not ended, across projects.
type PausingLister interface {
	ListPausing() ([]*App, error)
}

// ListPausing lists the stop that began longest ago first. It gives the ids and the status only: who ends a stop reads the
// app under its lease, and a record that cannot be read holds up no other app.
func (s *PostgresAppStore) ListPausing() ([]*App, error) {
	rows, err := s.db.Query(`SELECT project_id, id, status FROM apps WHERE status = $1 ORDER BY updated_at, id`, StatusPausing)
	if err != nil {
		return nil, fmt.Errorf("list pausing apps: %w", err)
	}
	defer rows.Close()
	var out []*App
	for rows.Next() {
		app := &App{}
		if err := rows.Scan(&app.ProjectID, &app.ID, &app.Status); err != nil {
			return nil, fmt.Errorf("scan pausing app: %w", err)
		}
		out = append(out, app)
	}
	return out, rows.Err()
}
