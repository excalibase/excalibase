package postgres

import (
	"database/sql"
	"errors"
	"fmt"

	"github.com/excalibase/provisioning-poc/internal/storage"
)

// An account deletion holding the project holds its teardown (EXC-989): a cancelled one still bringing it back,
// or a pending one that can still be cancelled. The share lock orders the claim with writes to the row.
const restoringProjectSQL = `SELECT 1 FROM account_deletions WHERE $1 = ANY(queued_projects) AND (status = 'restoring' OR (status = 'pending' AND due_at > now())) LIMIT 1 FOR SHARE`

// refuseDeletionClaim is every guard the deletion claim runs under the org lock and the project's row lock.
func refuseDeletionClaim(tx *sql.Tx, projectID string) error {
	if err := refuseDeletionWhileOthersDepend(tx, projectID); err != nil {
		return err
	}
	return refuseDeletionWhileRestoring(tx, projectID)
}

// refuseDeletionWhileRestoring is the claim's guard for a project an account deletion holds.
func refuseDeletionWhileRestoring(tx *sql.Tx, projectID string) error {
	var found int
	err := tx.QueryRow(restoringProjectSQL, projectID).Scan(&found)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil
	case err != nil:
		return fmt.Errorf("read account deletions: %w", err)
	}
	return fmt.Errorf("%w: %w: %s", storage.ErrProjectHeldByAccountDeletion, storage.ErrProjectBusy, projectID)
}
