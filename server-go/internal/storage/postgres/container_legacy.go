package postgres

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

// A database row made through the legacy path (Create) owns a container it shares an id with. The
// mirror triggers of P1 to P5 wrote that container; since EXC-945 (P6) these functions do, inside the
// caller's transaction. A native container (made by the API) is never driven by its database.

const containerMintAttempts = 5

const (
	tableSites         = "sites"
	deleteContainerSQL = `DELETE FROM projects WHERE id = $1`
)

// newContainer is what a new database row says about its container.
type newContainer struct {
	projectID, orgID, ownerID, name, namespace, status string
	created                                            any
}

// ensureContainer returns the container for a new database row: the one a retry of the same id left behind
// (same org, no live database holding it), else a new one that carries the row's id as legacy_id.
func ensureContainer(q execQuerier, c newContainer) (string, error) {
	projectID, orgID := c.projectID, c.orgID
	var existingID, existingOrg string
	err := q.QueryRow(`SELECT id, org_id FROM projects WHERE legacy_id = $1 FOR UPDATE`, projectID).Scan(&existingID, &existingOrg)
	legacyTaken := false
	switch {
	case err == nil:
		reusable, err := containerFree(q, existingID)
		if err != nil {
			return "", err
		}
		if existingOrg == orgID && reusable {
			if _, err := q.Exec(`UPDATE projects SET status = 'ACTIVE', deleted_at = NULL, updated_at = now() WHERE id = $1`, existingID); err != nil {
				return "", fmt.Errorf("reuse container %s: %w", existingID, err)
			}
			return existingID, nil
		}
		legacyTaken = true
		if err := recordContainerNote(q, projectID, "legacy_id is held by container "+existingID+" of another org or with a live database: new container has no legacy_id"); err != nil {
			return "", err
		}
	case !errors.Is(err, sql.ErrNoRows):
		return "", fmt.Errorf("look for the container of %s: %w", projectID, err)
	}
	return mintContainer(q, c, legacyTaken)
}

// mintContainer makes a new container for the row, with the row's id as legacy_id unless another container holds it.
func mintContainer(q execQuerier, c newContainer, legacyTaken bool) (string, error) {
	for attempt := 0; attempt < containerMintAttempts; attempt++ {
		var minted string
		err := q.QueryRow(`
			INSERT INTO projects (id, org_id, owner_id, name, namespace, status, deletion_scheduled_at, deletion_due_at, legacy_id, created_at, native)
			SELECT container_mint_id(), $1::text, $2::text, $3::text, $4::text, container_status_of($5::text), NULL, NULL, CASE WHEN $6::boolean THEN NULL ELSE $7::text END, COALESCE($8::timestamptz, now()), FALSE
			ON CONFLICT DO NOTHING
			RETURNING id`, c.orgID, c.ownerID, c.name, c.namespace, c.status, legacyTaken, c.projectID, c.created).Scan(&minted)
		if err == nil {
			return minted, nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return "", fmt.Errorf("make a container for %s: %w", c.projectID, err)
		}
	}
	return "", fmt.Errorf("make a container for %s: %d minted ids were taken", c.projectID, containerMintAttempts)
}

func containerFree(q execQuerier, containerID string) (bool, error) {
	var held bool
	if err := q.QueryRow(`SELECT EXISTS (SELECT 1 FROM database_instances WHERE container_id = $1)`, containerID).Scan(&held); err != nil {
		return false, fmt.Errorf("count the databases of %s: %w", containerID, err)
	}
	return !held, nil
}

// recordContainerNote keeps what a person should look at, as the triggers did. A failed note is an error: in a
// transaction it would otherwise abort the next statement and hide its own cause.
func recordContainerNote(q execQuerier, key, message string) error {
	if _, err := q.Exec(`INSERT INTO container_sync_errors (trigger_name, table_name, key, message, level) VALUES ('legacy', 'database_instances', $1, $2, 'info')`, key, message); err != nil {
		return fmt.Errorf("record a note for %s: %w", key, err)
	}
	return nil
}

// mirrorContainer copies what the container shows of a legacy database (owner, name, status, deletion
// times) while the container holds exactly that one database. On Kubernetes the database must live in the
// container's own namespace, and the namespace is never written: the container's namespace is where the
// project's apps run, and a database added later in a namespace of its own (EXC-946) must not rename it or
// drive the project. On a single host the row's namespace is its container name, rewritten after the
// insert, so the container follows it as before. A native container, one a delete marked DELETED, and a
// container of several databases are never touched.
func mirrorContainer(q execQuerier, projectID string) error {
	_, err := q.Exec(`
		UPDATE projects p SET org_id = d.org_id, owner_id = d.owner_id, name = COALESCE(d.project_name, ''),
			namespace = CASE WHEN d.deployment_mode = 'k8s' THEN p.namespace ELSE d.namespace END,
			status = container_status_of(d.status), deletion_scheduled_at = d.deletion_scheduled_at, deletion_due_at = d.deletion_due_at, updated_at = now()
		FROM database_instances d
		WHERE d.project_id = $1 AND p.id = d.container_id AND NOT p.native AND p.status <> 'DELETED'
		  AND (d.deployment_mode <> 'k8s' OR p.namespace = d.namespace)
		  AND NOT EXISTS (SELECT 1 FROM database_instances o WHERE o.container_id = d.container_id AND o.project_id <> d.project_id)
		  AND (p.org_id IS DISTINCT FROM d.org_id OR p.owner_id IS DISTINCT FROM d.owner_id
		    OR p.name IS DISTINCT FROM COALESCE(d.project_name, '') OR p.namespace IS DISTINCT FROM d.namespace
		    OR p.status IS DISTINCT FROM container_status_of(d.status)
		    OR p.deletion_scheduled_at IS DISTINCT FROM d.deletion_scheduled_at OR p.deletion_due_at IS DISTINCT FROM d.deletion_due_at)`, projectID)
	if err != nil {
		return fmt.Errorf("mirror %s into its container: %w", projectID, err)
	}
	return nil
}

// containerHeldBy is the part of a removal check that stops a container going: what still belongs to it.
// Apps and sites keep it; so do service backups, pauses and metrics. A queued log deletion does not: it goes by project id.
const containerHeldBy = `
	EXISTS (SELECT 1 FROM database_instances WHERE container_id = $1)
	OR EXISTS (SELECT 1 FROM apps WHERE container_id = $1)
	OR EXISTS (SELECT 1 FROM sites WHERE container_id = $1)
	OR EXISTS (SELECT 1 FROM service_backups WHERE container_id = $1)
	OR EXISTS (SELECT 1 FROM service_pauses WHERE container_id = $1)
	OR EXISTS (SELECT 1 FROM service_metrics WHERE container_id = $1)`

// lockEmptyContainerSQL locks a container only when it holds no database, app or site. Its service backups do not keep it:
// the delete moves them to the retained table after the lock is taken. Pause and metric rows are cleared by the delete itself.
const lockEmptyContainerSQL = `SELECT id FROM projects WHERE id = $1 AND NOT (
	EXISTS (SELECT 1 FROM database_instances WHERE container_id = $1)
	OR EXISTS (SELECT 1 FROM apps WHERE container_id = $1)
	OR EXISTS (SELECT 1 FROM sites WHERE container_id = $1)) FOR UPDATE`

// removeContainerRows deletes what a container owns once nothing holds it: its rows in every container-level
// table except apps and sites (which hold it). The foreign keys then let the container go.
func removeContainerRows(q execQuerier, containerID string) error {
	for _, table := range ConstrainedContainerTables() {
		if table == "apps" || table == tableSites {
			continue
		}
		if _, err := q.Exec(`DELETE FROM `+table+` WHERE container_id = $1`, containerID); err != nil { //nolint:gosec // the table is from the fixed classification, never from input
			return fmt.Errorf("delete the %s rows of %s: %w", table, containerID, err)
		}
	}
	return nil
}

// settleContainerAfterDelete is what happens to a legacy container when its database row is deleted: it goes
// with its last database, or is marked DELETED for the sweep when apps, sites or unfinished work still hold it.
// A native container outlives its databases.
func settleContainerAfterDelete(q execQuerier, projectID, containerID string) error {
	var native bool
	if err := q.QueryRow(`SELECT native FROM projects WHERE id = $1 FOR UPDATE`, containerID).Scan(&native); errors.Is(err, sql.ErrNoRows) {
		return nil
	} else if err != nil {
		return fmt.Errorf("read container %s: %w", containerID, err)
	}
	if native {
		return nil
	}
	var siblings, holding bool
	if err := q.QueryRow(`SELECT EXISTS (SELECT 1 FROM database_instances WHERE container_id = $1)`, containerID).Scan(&siblings); err != nil {
		return fmt.Errorf("count the databases of %s: %w", containerID, err)
	}
	if siblings {
		return nil
	}
	if err := q.QueryRow(`SELECT `+strings.TrimSpace(containerHeldBy), containerID).Scan(&holding); err != nil {
		return fmt.Errorf("check what holds %s: %w", containerID, err)
	}
	if holding {
		if _, err := q.Exec(`UPDATE projects SET status = 'DELETED', deleted_at = now(), updated_at = now() WHERE id = $1`, containerID); err != nil {
			return fmt.Errorf("mark container %s deleted: %w", containerID, err)
		}
		return recordContainerNote(q, projectID, "container "+containerID+" kept and marked DELETED: apps, sites or unfinished work remain")
	}
	if err := removeContainerRows(q, containerID); err != nil {
		return err
	}
	if _, err := q.Exec(deleteContainerSQL, containerID); err != nil {
		return fmt.Errorf("delete container %s: %w", containerID, err)
	}
	return nil
}
