package postgres

import (
	"database/sql"
	"errors"
	"fmt"

	"github.com/excalibase/provisioning-poc/internal/storage"
)

// An account deletion holding the project holds its teardown (EXC-989): a cancelled one still bringing it back,
// or a pending one that can still be cancelled. While the holder's own waiting one is held, by a suspension or
// because its new cancel link is not sent yet, nothing it names is torn down that has not started (EXC-1134). A
// delete-now is never held for these. Whatever a pending deletion moved toward deletion, or deletes now, is held
// while somebody else uses its organization. The share lock orders the claim with writes to the row.
const restoringProjectSQL = `SELECT 1 FROM account_deletions a WHERE ($1 = ANY(a.queued_projects) AND (a.status = 'restoring' OR (a.status = 'pending' AND a.due_at > now())))
	OR (a.status = 'pending' AND a.requested_by = 'self' AND ($1 = ANY(a.queued_projects) OR $1 = ANY(a.scheduled_projects))
		AND NOT a.delete_now AND (a.link_owed OR EXISTS (SELECT 1 FROM abuse_suspensions s WHERE s.user_id = a.user_id))
		AND EXISTS (SELECT 1 FROM database_instances i WHERE i.project_id = $1 AND i.status NOT IN ('DELETING', 'BACKUPS_PENDING_DELETE')))
	OR (a.status = 'pending' AND ($1 = ANY(a.queued_projects) OR (a.delete_now AND $1 = ANY(a.scheduled_projects)))
		AND EXISTS (SELECT 1 FROM database_instances i JOIN orgs o ON o.id = i.org_id AND o.owner_id = a.user_id
			WHERE i.project_id = $1 AND i.status NOT IN ('DELETING', 'BACKUPS_PENDING_DELETE') AND EXISTS (SELECT 1 FROM org_other_people(o.id, o.owner_id))))
	LIMIT 1 FOR SHARE`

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
