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

// InsertContainerDatabase adds a database to a container (EXC-946). See storage.ProjectWriter. The org lock
// is taken first, so the count of what the container holds, the stub it may fill and the budget it is
// admitted against are all read under one lock: two adds cannot both take the last of the budget, or both
// be the container's first.
func (w *projectWriter) InsertContainerDatabase(ctx context.Context, inst *domain.DatabaseInstance, containerID string, more bool) (string, error) {
	if w.tx == nil {
		return "", storage.ErrV2WriteOutsideTransaction
	}
	if err := lockOrgProjectSlots(ctx, w.tx, inst.OrgID); err != nil {
		return "", fmt.Errorf("lock the org before adding a database: %w", err)
	}
	if err := requireOpenContainer(ctx, w.tx, containerID, inst.OrgID); err != nil {
		return "", err
	}
	if err := refuseWhileAppsDatabaseLeaves(ctx, w.tx, containerID); err != nil {
		return "", err
	}
	held, err := databasesHeldBy(ctx, w.tx, containerID)
	if err != nil {
		return "", err
	}
	if held.databases > 0 && !more {
		return "", fmt.Errorf("container %s: %w", containerID, storage.ErrProjectHasDatabase)
	}
	if held.stub != "" && !inst.IsReadReplica() {
		inst.ProjectID = held.stub
		if err := w.store.recordChoices(ctx, w.tx, inst, string(domain.StatusActive)); err != nil {
			return "", err
		}
		return held.stub, markStubFilled(ctx, w.tx, inst)
	}
	if err := refuseTakenDatabaseName(ctx, w.tx, containerID, inst); err != nil {
		return "", err
	}
	if err := nameBesideOthers(ctx, w.tx, containerID, inst); err != nil {
		return "", err
	}
	if err := w.store.admitInsert(ctx, w.tx, inst, containerID); err != nil {
		return "", err
	}
	w.addedDatabases = append(w.addedDatabases, inst.ProjectID)
	return inst.ProjectID, nil
}

// requireOpenContainer locks the container row and refuses one that is gone, closing or another org's: all
// answer the same not-found, so an id of another org says nothing.
func requireOpenContainer(ctx context.Context, tx *sql.Tx, containerID, orgID string) error {
	var status string
	err := tx.QueryRowContext(ctx, `SELECT status FROM projects WHERE id = $1 AND org_id = $2 FOR SHARE`, containerID, orgID).Scan(&status)
	if errors.Is(err, sql.ErrNoRows) {
		return storage.ErrContainerNotFound
	}
	if err != nil {
		return fmt.Errorf("read the container: %w", err)
	}
	if status != string(domain.ProjectActive) {
		return storage.ErrContainerNotFound
	}
	return nil
}

// containerDatabases is what a container holds: how many real databases (a read replica is not one, and a
// database being removed is not either), and the id of the database-less stub an add may fill.
type containerDatabases struct {
	databases int
	stub      string
}

func databasesHeldBy(ctx context.Context, tx *sql.Tx, containerID string) (containerDatabases, error) {
	rows, err := tx.QueryContext(ctx, `
		SELECT project_id, no_database AND status = 'ACTIVE'
		FROM database_instances
		WHERE container_id = $1 AND kind <> 'READ_REPLICA' AND status <> ALL($2)
		FOR UPDATE`, containerID, pq.Array(deletionStatuses))
	if err != nil {
		return containerDatabases{}, fmt.Errorf("read the container's databases: %w", err)
	}
	defer rows.Close()
	var held containerDatabases
	for rows.Next() {
		var id string
		var stub bool
		if err := rows.Scan(&id, &stub); err != nil {
			return containerDatabases{}, fmt.Errorf("read the container's databases: %w", err)
		}
		if stub && held.stub == "" {
			held.stub = id
			continue
		}
		held.databases++
	}
	return held, rows.Err()
}

// markStubFilled moves a stub that was just filled out of the ACTIVE stub state, in the same transaction, and
// writes what the fill was admitted as: its tier and kind. The namespace stays the stub's own, which apps and
// the interrupted-add recovery resolve from the row, so inst is given it and the add builds there. What an
// earlier failed add left on the row is cleared, as the legacy move clears it. The reservation was recorded by
// the fill; PROVISIONING holds the same size, so nothing grows here. Without this move the next add would find
// the same stub, read its reservation as a retry, and charge nothing.
func markStubFilled(ctx context.Context, tx *sql.Tx, inst *domain.DatabaseInstance) error {
	err := tx.QueryRowContext(ctx, `
		UPDATE database_instances
		SET status = 'PROVISIONING', current_stage = 'VALIDATING', tier = $2, kind = $3,
		    failure_reason = '', failure_stage = '', failure_step = '', rollback_log = '', current_step = '', updated_at = now()
		WHERE project_id = $1 AND no_database AND status = 'ACTIVE'
		RETURNING namespace`,
		inst.ProjectID, inst.Tier, inst.KindOrDefault()).Scan(&inst.Namespace)
	if err != nil {
		return fmt.Errorf("move the filled stub on: %w", err)
	}
	return nil
}

// refuseTakenDatabaseName refuses a second database whose name another database of the container has, one
// being deleted included: its row is there until the teardown ends. Read under the org lock an add takes.
func refuseTakenDatabaseName(ctx context.Context, tx *sql.Tx, containerID string, inst *domain.DatabaseInstance) error {
	if inst.IsReadReplica() {
		return nil
	}
	var taken bool
	err := tx.QueryRowContext(ctx, `
		SELECT EXISTS (SELECT 1 FROM database_instances
			WHERE container_id = $1 AND kind <> 'READ_REPLICA' AND lower(project_name) = lower($2))`,
		containerID, inst.ProjectName).Scan(&taken)
	if err != nil {
		return fmt.Errorf("check the database names of %s: %w", containerID, err)
	}
	if taken {
		return fmt.Errorf(refusedNameFormat, storage.ErrDatabaseNameTaken, inst.ProjectName)
	}
	return nil
}

// nameBesideOthers gives a database added beside others a database name none of them has, one being deleted
// included, and refuses a caller's that one has (EXC-1185). Read under the org lock an add takes.
func nameBesideOthers(ctx context.Context, tx *sql.Tx, containerID string, inst *domain.DatabaseInstance) error {
	if inst.IsReadReplica() {
		return nil
	}
	var others pq.StringArray
	err := tx.QueryRowContext(ctx, `
		SELECT coalesce(array_agg(coalesce(database_name, '')), '{}') FROM database_instances
		WHERE container_id = $1 AND kind <> 'READ_REPLICA'`, containerID).Scan(&others)
	if err != nil {
		return fmt.Errorf("read the database names of %s: %w", containerID, err)
	}
	return inst.NameBesideOthers(others)
}

const refusedNameFormat = "%w: %s"
