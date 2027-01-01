package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"

	"github.com/lib/pq"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// EXC-946: the database that lives in its project's own namespace shares it with the project's apps, and
// its delete removes that namespace. It is deleted last. The decision is made here, in the transaction
// that starts the deletion and under the org lock an add takes, so an add and a delete always see one
// another: whichever commits second is refused.

// leavingStatuses are a database on its way out: scheduled for deletion, or being torn down.
var leavingStatuses = append([]string{string(domain.StatusPendingDeletion)}, deletionStatuses...)

// refusedForFormat names the database a refusal is about.
const refusedForFormat = "%w (%s)"

// pauseReasonDeletion is the pause a scheduled deletion starts with (service.PauseReasonDeletion).
const pauseReasonDeletion = "deletion"

// lockOrgOfDatabase takes the org lock before any row of the org is locked, the order every add takes them in.
func lockOrgOfDatabase(ctx context.Context, tx *sql.Tx, projectID string) error {
	orgID, err := projectOrg(tx, projectID)
	if errors.Is(err, storage.ErrProjectNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	return lockOrgProjectSlots(ctx, tx, orgID)
}

// recordingDeletion are the statuses a deletion is recorded on, by its pause reason, before anything stops:
// a pause under way, a project already paused, and an upgrade left open.
var recordingDeletion = []string{string(domain.StatusPausing), string(domain.StatusPaused), string(domain.StatusUpgrading)}

// bareRecordingSQL is the same for a project without a database, which has nothing to pause and reads ACTIVE. Only
// for that: a running database may still carry the reason of a deletion given up long ago.
const bareRecordingSQL = `(d.no_database AND d.status = 'ACTIVE')`

// recordsDeletion reports a row that says, by its pause reason, that its deletion is under way.
func recordsDeletion(inst *domain.DatabaseInstance) bool {
	return inst.PauseReason == pauseReasonDeletion && (slices.Contains(recordingDeletion, inst.Status) ||
		inst.NoDatabase && inst.Status == string(domain.StatusActive))
}

// guardDeletionWrite runs before a row is written. The writes that change what the project's own database
// may do take the org lock an add takes: its schedule, the deletion recorded before it, and a sibling's cancel.
func guardDeletionWrite(ctx context.Context, tx *sql.Tx, inst *domain.DatabaseInstance) error {
	switch {
	case inst.Status == string(domain.StatusPendingDeletion):
		if err := guardCancelledAccountDeletion(ctx, tx, inst.ProjectID); err != nil {
			return err
		}
		return guardDeletionSchedule(ctx, tx, inst.ProjectID)
	case recordsDeletion(inst):
		return guardPauseForDeletion(ctx, tx, inst.ProjectID)
	case domain.IsDeletionStatus(inst.Status):
		return nil
	default:
		return guardDeletionCancel(ctx, tx, inst.ProjectID)
	}
}

// guardDeletionSchedule lets the project's own database be scheduled once every sibling is scheduled or
// being deleted.
func guardDeletionSchedule(ctx context.Context, tx *sql.Tx, projectID string) error {
	if err := lockOrgOfDatabase(ctx, tx, projectID); err != nil {
		return fmt.Errorf("lock the org before scheduling a deletion: %w", err)
	}
	if err := refuseProtectedRow(ctx, tx, projectID); err != nil {
		return err
	}
	stopped, err := stoppedForDeletion(ctx, tx, projectID)
	if err != nil || stopped {
		return err
	}
	return refuseWhileSiblingsStay(tx, projectID, leavingStatuses)
}

const stoppedForDeletionSQL = `SELECT (d.status = ANY($3) OR ` + bareRecordingSQL + `) AND COALESCE(d.pause_reason, '') = $2 FROM database_instances d WHERE d.project_id = $1`

// stoppedForDeletion reports whether the row is already stopped for its deletion: its recorded pause says so. The
// recording was admitted by the guard; refusing the schedule now would leave it paused with nothing scheduled. The
// claim at the end of the grace period decides again, and refuses while a sibling stays.
func stoppedForDeletion(ctx context.Context, tx *sql.Tx, projectID string) (bool, error) {
	var stopped bool
	err := tx.QueryRowContext(ctx, stoppedForDeletionSQL, // NOSONAR: a constant statement, the values are bound
		projectID, pauseReasonDeletion, pq.Array(recordingDeletion)).Scan(&stopped)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read the pause of %s: %w", projectID, err)
	}
	return stopped, nil
}

// guardPauseForDeletion refuses recording a deletion as its schedule would be refused, before anything stops.
// A deletion already recorded records its progress.
func guardPauseForDeletion(ctx context.Context, tx *sql.Tx, projectID string) error {
	if err := lockOrgOfDatabase(ctx, tx, projectID); err != nil {
		return fmt.Errorf("lock the org before a pause for deletion: %w", err)
	}
	underWay, err := stoppedForDeletion(ctx, tx, projectID)
	if err != nil || underWay {
		return err
	}
	if err := refuseProtectedRow(ctx, tx, projectID); err != nil {
		return err
	}
	return refuseWhileSiblingsStay(tx, projectID, leavingStatuses)
}

// guardDeletionCancel refuses taking a scheduled database back while the database in its project's own
// namespace is being deleted: that teardown started once this one was due to go.
func guardDeletionCancel(ctx context.Context, tx *sql.Tx, projectID string) error {
	var scheduled bool
	err := tx.QueryRowContext(ctx, `SELECT status = $2 FROM database_instances WHERE project_id = $1`,
		projectID, string(domain.StatusPendingDeletion)).Scan(&scheduled)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && !scheduled) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read the status of %s: %w", projectID, err)
	}
	if err := lockOrgOfDatabase(ctx, tx, projectID); err != nil {
		return fmt.Errorf("lock the org before cancelling a deletion: %w", err)
	}
	var appsDeleting bool
	err = tx.QueryRowContext(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM database_instances s
			JOIN database_instances d ON d.container_id = s.container_id AND d.project_id <> s.project_id
			JOIN projects p ON p.id = d.container_id AND p.namespace = d.namespace
			WHERE s.project_id = $1 AND s.status = $2 AND d.status = ANY($3))`,
		projectID, string(domain.StatusPendingDeletion), pq.Array(deletionStatuses)).Scan(&appsDeleting)
	if err != nil {
		return fmt.Errorf("check the project's own database: %w", err)
	}
	if appsDeleting {
		return fmt.Errorf("%w: %s goes with the project's own database", storage.ErrProjectDeleting, projectID)
	}
	return nil
}

// refuseDeletionWhileOthersDepend is the delete guard of the claim: replicas that stream from the database,
// and databases that share its project while it holds the project's namespace. The caller holds the org lock.
// A sibling holds the claim until its own teardown has started: a sibling only scheduled can still be cancelled.
func refuseDeletionWhileOthersDepend(tx *sql.Tx, projectID string) error {
	if err := refuseWhileReplicasStream(tx, projectID); err != nil {
		return err
	}
	return refuseWhileSiblingsStay(tx, projectID, deletionStatuses)
}

// refuseWhileSiblingsStay is the one check a delete, its schedule and its recording make beside the project's
// databases: the project's own namespace database waits for them, and any database that has apps or sites
// filed under it, which its delete purges, is refused while a sibling stays.
func refuseWhileSiblingsStay(q execQuerier, projectID string, statuses []string) error {
	if err := refuseAppsNamespaceWithSiblings(q, projectID, statuses, statuses); err != nil {
		return err
	}
	return refuseAppsOrSitesWithSiblings(q, projectID, statuses)
}

// refuseAppsOrSitesWithSiblings refuses a database that has an app or a site filed under its id while a
// sibling whose status is not in gone stays: the delete purges both.
func refuseAppsOrSitesWithSiblings(q execQuerier, projectID string, gone []string) error {
	var sibling string
	err := q.QueryRow(`
		SELECT o.project_id FROM database_instances d
		JOIN database_instances o ON o.container_id = d.container_id AND o.project_id <> d.project_id
		WHERE d.project_id = $1 AND d.status <> ALL($2) AND o.status <> ALL($2)
		  AND (EXISTS (SELECT 1 FROM apps a WHERE a.project_id = d.project_id)
		    OR EXISTS (SELECT 1 FROM sites s WHERE s.project_id = d.project_id))
		ORDER BY o.project_id LIMIT 1`,
		projectID, pq.Array(gone)).Scan(&sibling)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("check the apps and sites of %s: %w", projectID, err)
	}
	return &storage.DatabaseHoldsAppsError{ProjectID: projectID, HeldBy: sibling}
}

// refuseWhileReplicasStream is the check that makes the delete guard hold against a replica create racing
// the claim: it runs under the source's row lock, where a replica that committed first is visible.
func refuseWhileReplicasStream(q execQuerier, projectID string) error {
	var streaming bool
	if err := q.QueryRow(`SELECT EXISTS (SELECT 1 FROM database_instances WHERE kind = 'READ_REPLICA' AND source_project_id = $1)`,
		projectID).Scan(&streaming); err != nil {
		return fmt.Errorf("check for replicas: %w", err)
	}
	if streaming {
		return fmt.Errorf(refusedForFormat, storage.ErrSourceHasReplicas, projectID)
	}
	return nil
}

// refuseAppsNamespaceWithSiblings refuses the database in its project's own namespace while a sibling whose
// status is not in gone stays, naming that sibling. A row whose own status is in decided has had the
// decision made already and is never refused.
func refuseAppsNamespaceWithSiblings(q execQuerier, projectID string, decided, gone []string) error {
	var sibling string
	err := q.QueryRow(`
		SELECT o.project_id FROM database_instances d
		JOIN projects p ON p.id = d.container_id AND p.namespace = d.namespace
		JOIN database_instances o ON o.container_id = d.container_id AND o.project_id <> d.project_id
		WHERE d.project_id = $1 AND d.status <> ALL($2) AND o.status <> ALL($3)
		ORDER BY o.project_id LIMIT 1`,
		projectID, pq.Array(decided), pq.Array(gone)).Scan(&sibling)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("check the databases beside %s: %w", projectID, err)
	}
	return &storage.AppsNamespaceHeldError{ProjectID: projectID, HeldBy: sibling}
}

const appsDatabaseLeavesSQL = `
		SELECT EXISTS (
			SELECT 1 FROM database_instances d
			JOIN projects p ON p.id = d.container_id AND p.namespace = d.namespace
			WHERE d.container_id = $1
			  AND (d.status = ANY($2) OR (d.pause_reason = $3 AND (d.status = ANY($4) OR ` + bareRecordingSQL + `))))`

// refuseWhileAppsDatabaseLeaves refuses an add to a container whose own-namespace database is on its way
// out: scheduled, being deleted, or recorded for a deletion that has not been scheduled yet. The
// namespace the project's apps run in goes with it. The caller holds the org lock.
func refuseWhileAppsDatabaseLeaves(ctx context.Context, tx *sql.Tx, containerID string) error {
	var leaving bool
	err := tx.QueryRowContext(ctx, appsDatabaseLeavesSQL, // NOSONAR: a constant statement, the values are bound
		containerID, pq.Array(leavingStatuses), pauseReasonDeletion, pq.Array(recordingDeletion)).Scan(&leaving)
	if err != nil {
		return fmt.Errorf("check the project's own database: %w", err)
	}
	if leaving {
		return fmt.Errorf("container %s: %w", containerID, storage.ErrProjectDeleting)
	}
	return nil
}

var _ storage.DeletionCancelChecker = (*Store)(nil)

// CheckDeletionCancel runs the guard of a cancel's write and writes nothing. See storage.DeletionCancelChecker.
func (s *Store) CheckDeletionCancel(ctx context.Context, projectID string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("check the cancel of %s: %w", projectID, err)
	}
	defer func() { _ = tx.Rollback() }()
	return guardDeletionCancel(ctx, tx, projectID)
}

var _ storage.DeletionHoldRecorder = (*Store)(nil)

// RecordDeletionHeldBy names the sibling that keeps the due deletion of a scheduled row from starting.
// See storage.DeletionHoldRecorder.
func (s *Store) RecordDeletionHeldBy(projectID, heldBy string) error {
	res, err := s.db.Exec(`UPDATE database_instances SET deletion_held_by = $2 WHERE project_id = $1 AND status = $3`,
		projectID, heldBy, string(domain.StatusPendingDeletion))
	if err != nil {
		return fmt.Errorf("record what holds the deletion of %s: %w", projectID, err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if affected == 0 {
		return fmt.Errorf("%w: %s is not scheduled for deletion", storage.ErrProjectStatusChanged, projectID)
	}
	return nil
}

var _ storage.SiblingChecker = (*Store)(nil)

// SiblingStays reports whether a database of the project, other than projectID, is neither scheduled for
// deletion nor being deleted, read under the org lock an add and a delete take. See storage.SiblingChecker.
func (s *Store) SiblingStays(ctx context.Context, projectID string) (bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, fmt.Errorf("check the databases beside %s: %w", projectID, err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := lockOrgOfDatabase(ctx, tx, projectID); err != nil {
		return false, fmt.Errorf("lock the org before reading the databases beside %s: %w", projectID, err)
	}
	var stays bool
	err = tx.QueryRowContext(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM database_instances d
			JOIN database_instances o ON o.container_id = d.container_id AND o.project_id <> d.project_id
			WHERE d.project_id = $1 AND o.kind <> 'READ_REPLICA' AND o.status <> ALL($2))`,
		projectID, pq.Array(leavingStatuses)).Scan(&stays)
	if err != nil {
		return false, fmt.Errorf("check the databases beside %s: %w", projectID, err)
	}
	return stays, nil
}

// cancelledAccountDeletionSQL reads whether the deletion recorded on a project is one an account deletion asked for
// that has since been cancelled. It locks the account's row, so it orders with a cancel under way.
const cancelledAccountDeletionSQL = `SELECT a.status = 'restoring' AND COALESCE(d.deletion_scheduled_at <= a.restored_at, true) FROM database_instances d JOIN orgs o ON o.id = d.org_id JOIN account_deletions a ON a.user_id = o.owner_id WHERE d.project_id = $1 AND d.status <> 'PENDING_DELETION' AND d.deletion_scheduled_at >= a.requested_at FOR SHARE OF a`

// guardCancelledAccountDeletion refuses to schedule what a cancelled account deletion asked for, however late the
// run that would schedule it is (EXC-1260).
func guardCancelledAccountDeletion(ctx context.Context, tx *sql.Tx, projectID string) error {
	var cancelled bool
	err := tx.QueryRowContext(ctx, cancelledAccountDeletionSQL, projectID).Scan(&cancelled)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil
	case err != nil:
		return fmt.Errorf("read the account deletion of %s: %w", projectID, err)
	case cancelled:
		return fmt.Errorf("%w: the account deletion that asked to delete %s was cancelled", storage.ErrProjectStatusChanged, projectID)
	}
	return nil
}
