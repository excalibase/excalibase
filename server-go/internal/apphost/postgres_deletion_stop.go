package apphost

import "fmt"

var _ DeletionStopRecorder = (*PostgresAppStore)(nil)

// DeletionStopRecorder writes which apps a project deletion paused.
type DeletionStopRecorder interface {
	// RecordStoppedByDeletion sets or clears the mark. It is observed state: it never moves the app's version.
	RecordStoppedByDeletion(projectID, id string, stopped bool) error
}

// RecordStoppedByDeletion writes the mark inside the stored record without touching its version.
func (s *PostgresAppStore) RecordStoppedByDeletion(projectID, id string, stopped bool) error {
	if err := ValidateProjectID(projectID); err != nil {
		return err
	}
	if err := ValidateID(id); err != nil {
		return err
	}
	res, err := s.db.Exec(`UPDATE apps SET doc = jsonb_set(doc, '{stoppedByDeletion}', to_jsonb($3::boolean)) WHERE project_id = $1 AND id = $2`,
		projectID, id, stopped)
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
