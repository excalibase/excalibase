package postgres

import (
	"fmt"

	"github.com/excalibase/provisioning-poc/internal/storage"
)

// UpdateCopiesIfStatus records how many copies the database runs, only while the
// row still holds expected. See storage.ProjectCopiesStore.
func (s *Store) UpdateCopiesIfStatus(projectID string, copies int, expected string) error {
	res, err := s.db.Exec(`UPDATE database_instances SET copies = $2, updated_at = now() WHERE project_id = $1 AND status = $3`,
		projectID, copies, expected)
	if err != nil {
		return fmt.Errorf("record copies: %w", err)
	}
	changed, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("record copies: %w", err)
	}
	if changed == 0 {
		return s.explainCopiesMiss(projectID, expected)
	}
	return nil
}

func (s *Store) explainCopiesMiss(projectID, expected string) error {
	found, err := s.FindByProjectID(projectID)
	if err != nil {
		return err
	}
	if found == nil {
		return storage.ErrProjectNotFound
	}
	return fmt.Errorf("%w: %s is %s, expected %s", storage.ErrProjectStatusChanged, projectID, found.Status, expected)
}

// FillCopiesIfUnset writes copies into a row that has none and reports whether it
// did, so a lazy read never overwrites a choice. See storage.ProjectCopiesStore.
func (s *Store) FillCopiesIfUnset(projectID string, copies int) (bool, error) {
	res, err := s.db.Exec(`UPDATE database_instances SET copies = $2 WHERE project_id = $1 AND copies IS NULL`, projectID, copies)
	if err != nil {
		return false, fmt.Errorf("fill copies: %w", err)
	}
	changed, err := res.RowsAffected()
	return changed > 0, err
}
