package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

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

// guardDeletionSchedule runs before a row is written PENDING_DELETION.
func guardDeletionSchedule(ctx context.Context, tx *sql.Tx, inst *domain.DatabaseInstance) error {
	if inst.Status != string(domain.StatusPendingDeletion) {
		return nil
	}
	if err := lockOrgOfDatabase(ctx, tx, inst.ProjectID); err != nil {
		return fmt.Errorf("lock the org before scheduling a deletion: %w", err)
	}
	return refuseAppsNamespaceWithSiblings(tx, inst.ProjectID, leavingStatuses)
}

// refuseDeletionWhileOthersDepend is the delete guard of the claim: replicas that stream from the database,
// and databases that share its project while it holds the project's namespace. The caller holds the org lock.
func refuseDeletionWhileOthersDepend(tx *sql.Tx, projectID string) error {
	if err := refuseWhileReplicasStream(tx, projectID); err != nil {
		return err
	}
	return refuseAppsNamespaceWithSiblings(tx, projectID, deletionStatuses)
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

// refuseAppsNamespaceWithSiblings refuses starting the deletion of the database in its project's own
// namespace while a sibling stays. A sibling that is itself scheduled or being deleted does not hold it. A
// row whose status is in decided has had the decision made already and is never refused.
func refuseAppsNamespaceWithSiblings(q execQuerier, projectID string, decided []string) error {
	var held bool
	err := q.QueryRow(`
		SELECT EXISTS (
			SELECT 1 FROM database_instances d
			JOIN projects p ON p.id = d.container_id AND p.namespace = d.namespace
			JOIN database_instances o ON o.container_id = d.container_id AND o.project_id <> d.project_id
			WHERE d.project_id = $1 AND d.status <> ALL($2) AND o.status <> ALL($3))`,
		projectID, pq.Array(decided), pq.Array(leavingStatuses)).Scan(&held)
	if err != nil {
		return fmt.Errorf("check the databases beside %s: %w", projectID, err)
	}
	if held {
		return fmt.Errorf(refusedForFormat, storage.ErrDatabaseHoldsProjectApps, projectID)
	}
	return nil
}

// refuseWhileAppsDatabaseLeaves refuses an add to a container whose own-namespace database is on its way
// out: scheduled, being deleted, or pausing or paused for a deletion that has not been scheduled yet. The
// namespace the project's apps run in goes with it. The caller holds the org lock.
func refuseWhileAppsDatabaseLeaves(ctx context.Context, tx *sql.Tx, containerID string) error {
	var leaving bool
	err := tx.QueryRowContext(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM database_instances d
			JOIN projects p ON p.id = d.container_id AND p.namespace = d.namespace
			WHERE d.container_id = $1
			  AND (d.status = ANY($2) OR (d.pause_reason = $3 AND d.status IN ('PAUSING', 'PAUSED'))))`,
		containerID, pq.Array(leavingStatuses), pauseReasonDeletion).Scan(&leaving)
	if err != nil {
		return fmt.Errorf("check the project's own database: %w", err)
	}
	if leaving {
		return fmt.Errorf("container %s: %w", containerID, storage.ErrProjectDeleting)
	}
	return nil
}

// RecordDeletionHeldBy names the sibling that keeps the due deletion of a scheduled row from starting.
// See storage.DeletionHoldRecorder.
func (s *Store) RecordDeletionHeldBy(projectID, heldBy string) error {
	return nil
}
