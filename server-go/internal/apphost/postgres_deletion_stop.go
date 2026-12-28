package apphost

import (
	"errors"
	"fmt"
)

var _ DeletionStopRecorder = (*PostgresAppStore)(nil)

// DeletionStopRecorder writes which apps a project deletion paused.
type DeletionStopRecorder interface {
	// RecordStoppedByDeletion sets or clears the mark. It is observed state: it never moves the app's version.
	RecordStoppedByDeletion(projectID, id string, stopped bool) error
	// LeaveStoppedForOwner keeps the mark of an app whose deletion was scheduled: the platform never starts it.
	LeaveStoppedForOwner(projectID, id string) error
	// KeepStopped ends the mark of an app that is paused and still has it. Any other app is left as it is.
	KeepStopped(projectID, id string) error
}

// RecordStoppedByDeletion writes the mark inside the stored record without touching its version.
func (s *PostgresAppStore) RecordStoppedByDeletion(projectID, id string, stopped bool) error {
	return s.writeDeletionMark(projectID, id,
		`UPDATE apps SET doc = jsonb_set(jsonb_set(doc, '{stoppedByDeletion}', to_jsonb($3::boolean)), '{leftForOwner}', 'false') WHERE project_id = $1 AND id = $2`,
		projectID, id, stopped)
}

// LeaveStoppedForOwner leaves an app without the mark as it is.
func (s *PostgresAppStore) LeaveStoppedForOwner(projectID, id string) error {
	return s.writeDeletionMark(projectID, id,
		`UPDATE apps SET doc = jsonb_set(doc, '{leftForOwner}', to_jsonb(COALESCE((doc->>'stoppedByDeletion')::boolean, false))) WHERE project_id = $1 AND id = $2`,
		projectID, id)
}

// KeepStopped looks at the status in the write itself: an app somebody has started meanwhile is not touched.
func (s *PostgresAppStore) KeepStopped(projectID, id string) error {
	err := s.writeDeletionMark(projectID, id,
		`UPDATE apps SET doc = jsonb_set(jsonb_set(doc, '{stoppedByDeletion}', 'false'), '{leftForOwner}', 'false')
			WHERE project_id = $1 AND id = $2 AND status = $3 AND COALESCE((doc->>'stoppedByDeletion')::boolean, false)`,
		projectID, id, StatusStopped)
	if errors.Is(err, ErrAppNotFound) {
		return nil
	}
	return err
}

func (s *PostgresAppStore) writeDeletionMark(projectID, id, query string, args ...any) error {
	if err := ValidateProjectID(projectID); err != nil {
		return err
	}
	if err := ValidateID(id); err != nil {
		return err
	}
	res, err := s.db.Exec(query, args...)
	if err != nil {
		return fmt.Errorf("record the app's stop for deletion: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("record the app's stop for deletion: %w", err)
	}
	if affected == 0 {
		return ErrAppNotFound
	}
	return nil
}
