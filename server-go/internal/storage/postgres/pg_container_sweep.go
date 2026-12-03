package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// ownedTables hold the things a container is made of, found by container_id or by the project
// id the container was made for. Everything else that carries a project id (network samples,
// members, logs, drains) is history or bookkeeping and never keeps a marked container alive.
var ownedTables = []string{"apps", "sites"}

// serviceTables hold rows of services of every kind, by container.
var serviceTables = []string{"service_pauses", "service_backups", "service_metrics"}

// markedContainerFreeSQL finds one container the delete left marked DELETED, locked, when nothing still belongs
// to it. A reuse that locked the row first has already made it ACTIVE, so it is not found, and a sweep that won
// first makes the next insert mint a container. Ownership is judged as T3 judged it: by container_id, or by the
// project id the container was made for, because a row the previous binary wrote may not have its container_id
// yet. Never legacy_id alone, never a teardown status.
var markedContainerFreeSQL = markedContainerFreeStatement()

func markedContainerFreeStatement() string {
	var statement strings.Builder
	statement.WriteString(`SELECT p.id FROM projects p WHERE p.id = $1 AND p.status = 'DELETED'`)
	for _, table := range ownedTables {
		fmt.Fprintf(&statement, ` AND NOT EXISTS (SELECT 1 FROM %s t WHERE t.container_id = p.id OR (p.legacy_id IS NOT NULL AND t.project_id = p.legacy_id))`, table)
	}
	statement.WriteString(` AND NOT EXISTS (SELECT 1 FROM project_log_deletions t WHERE t.container_id = p.id AND t.state NOT IN ('done', 'refused', 'lost'))`)
	for _, table := range serviceTables {
		fmt.Fprintf(&statement, ` AND NOT EXISTS (SELECT 1 FROM %s t WHERE t.container_id = p.id)`, table)
	}
	statement.WriteString(` FOR UPDATE OF p`)
	return statement.String()
}

// sweepMarked removes one marked container and its leftover rows in one transaction, when nothing holds it.
func (s *Store) sweepMarked(ctx context.Context, id string) (bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, fmt.Errorf("begin the removal of %s: %w", id, err)
	}
	defer tx.Rollback() //nolint:errcheck // rollback after a commit is a no-op
	var found string
	err = tx.QueryRowContext(ctx, markedContainerFreeSQL, id).Scan(&found) //nolint:gosec // built from the table lists above, never from input
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("find %s: %w", id, err)
	}
	if err := removeContainerRows(tx, id); err != nil {
		return false, err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM projects WHERE id = $1`, id); err != nil {
		return false, fmt.Errorf("remove marked container %s: %w", id, err)
	}
	return true, tx.Commit()
}

// SweepDeletedContainers removes marked containers that no app or site holds
// any more and returns how many it removed (EXC-764 R2).
func (s *Store) SweepDeletedContainers(ctx context.Context) (int, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id FROM projects WHERE status = 'DELETED' ORDER BY id`)
	if err != nil {
		return 0, fmt.Errorf("list marked containers: %w", err)
	}
	var marked []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close()
			return 0, fmt.Errorf("scan marked container: %w", err)
		}
		marked = append(marked, id)
	}
	if err := rows.Err(); err != nil {
		return 0, fmt.Errorf("list marked containers: %w", err)
	}
	removed := 0
	var failed []error
	for _, id := range marked {
		gone, err := s.sweepMarked(ctx, id)
		if err != nil {
			failed = append(failed, fmt.Errorf("remove marked container %s: %w", id, err))
			continue
		}
		if gone {
			removed++
		}
	}
	return removed, errors.Join(failed...)
}

// StuckServices lists the apps and sites still hanging on a container marked DELETED, found as the
// sweep and T3 find them: by container_id, or by the project id the container was made for. A container
// a reuse made ACTIVE again holds nothing that is stuck.
func (s *Store) StuckServices(ctx context.Context, containerID string) ([]domain.StuckService, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT kind, project_id, id FROM (
			SELECT 'app' AS kind, t.project_id, t.id FROM apps t JOIN projects p ON p.id = $1 AND p.status = 'DELETED'
			  WHERE t.container_id = p.id OR (p.legacy_id IS NOT NULL AND t.project_id = p.legacy_id)
			UNION ALL
			SELECT 'site', t.project_id, t.id FROM sites t JOIN projects p ON p.id = $1 AND p.status = 'DELETED'
			  WHERE t.container_id = p.id OR (p.legacy_id IS NOT NULL AND t.project_id = p.legacy_id)
		) stuck ORDER BY kind, project_id, id`, containerID)
	if err != nil {
		return nil, fmt.Errorf("list what holds %s: %w", containerID, err)
	}
	defer rows.Close()
	var stuck []domain.StuckService
	for rows.Next() {
		var service domain.StuckService
		if err := rows.Scan(&service.Kind, &service.ProjectID, &service.ID); err != nil {
			return nil, fmt.Errorf("read what holds %s: %w", containerID, err)
		}
		stuck = append(stuck, service)
	}
	return stuck, rows.Err()
}

// ClearDerivedRows deletes the metric samples and pause records of a container marked DELETED.
// Service backups are never touched: a backup is deleted through its own retention and delete path.
func (s *Store) ClearDerivedRows(ctx context.Context, containerID string) error {
	for _, table := range []string{"service_metrics", "service_pauses"} {
		if _, err := s.db.ExecContext(ctx, `DELETE FROM `+table+` t USING projects p WHERE p.id = t.container_id AND p.id = $1 AND p.status = 'DELETED'`, containerID); err != nil { //nolint:gosec // the table is from the fixed pair above, never from input
			return fmt.Errorf("clear %s of %s: %w", table, containerID, err)
		}
	}
	return nil
}

// HoldingBackups lists the ids of the service backups that keep a container alive.
func (s *Store) HoldingBackups(ctx context.Context, containerID string) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id FROM service_backups WHERE container_id = $1 ORDER BY id`, containerID)
	if err != nil {
		return nil, fmt.Errorf("list backups of %s: %w", containerID, err)
	}
	defer rows.Close()
	ids := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("read a backup of %s: %w", containerID, err)
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// SweepContainer removes one container marked DELETED when nothing holds it any more and says
// whether it did; another marked container's failure never reaches this call.
func (s *Store) SweepContainer(ctx context.Context, containerID string) (bool, error) {
	return s.sweepMarked(ctx, containerID)
}
