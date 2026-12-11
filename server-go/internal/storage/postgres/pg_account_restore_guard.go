package postgres

import (
	"database/sql"
	"errors"
	"fmt"

	"github.com/excalibase/provisioning-poc/internal/storage"
)

// A cancelled account deletion still bringing the project back holds its teardown (EXC-989). The share lock
// orders the claim with the restore's own writes to the row.
const restoringProjectSQL = `SELECT 1 FROM account_deletions WHERE status = 'restoring' AND $1 = ANY(queued_projects) LIMIT 1 FOR SHARE`

// refuseDeletionClaim is every guard the deletion claim runs under the org lock and the project's row lock.
func refuseDeletionClaim(tx *sql.Tx, projectID string) error {
	if err := refuseDeletionWhileOthersDepend(tx, projectID); err != nil {
		return err
	}
	return refuseDeletionWhileRestoring(tx, projectID)
}

// refuseDeletionWhileRestoring is the claim's guard for a project an open account-deletion restore lists.
func refuseDeletionWhileRestoring(tx *sql.Tx, projectID string) error {
	var found int
	err := tx.QueryRow(restoringProjectSQL, projectID).Scan(&found)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil
	case err != nil:
		return fmt.Errorf("read account restores: %w", err)
	}
	return fmt.Errorf("%w: %w: %s", storage.ErrProjectBeingRestored, storage.ErrProjectBusy, projectID)
}
