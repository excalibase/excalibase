package postgres

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

// ownedTables hold the things a container is made of, found by container_id or by the project
// id the container was made for. Everything else that carries a project id (network samples,
// members, logs, drains) is history or bookkeeping and never keeps a marked container alive.
var ownedTables = []string{"apps", "sites"}

// serviceTables hold rows of services of every kind, by container.
var serviceTables = []string{"service_pauses", "service_backups", "service_metrics"}

// deleteMarkedContainerSQL removes one container the old binary's delete left
// marked DELETED, and only when nothing still belongs to it. One statement: a
// reuse that locked the row first has already made it ACTIVE, so it is not
// deleted, and a sweep that won first makes the next insert mint a container.
// Ownership is judged as T3 judges it: by container_id, or by the project id the
// container was made for, because a row the previous binary wrote may not have its
// container_id yet. Members and history left behind are accepted (plan section 4). Never legacy_id alone, never a teardown status.
var deleteMarkedContainerSQL = markedContainerDeleteStatement()

func markedContainerDeleteStatement() string {
	var statement strings.Builder
	statement.WriteString(`DELETE FROM projects p WHERE p.id = $1 AND p.status = 'DELETED'`)
	for _, table := range ownedTables {
		fmt.Fprintf(&statement, ` AND NOT EXISTS (SELECT 1 FROM %s t WHERE t.container_id = p.id OR (p.legacy_id IS NOT NULL AND t.project_id = p.legacy_id))`, table)
	}
	for _, table := range serviceTables {
		fmt.Fprintf(&statement, ` AND NOT EXISTS (SELECT 1 FROM %s t WHERE t.container_id = p.id)`, table)
	}
	return statement.String()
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
		result, err := s.db.ExecContext(ctx, deleteMarkedContainerSQL, id) //nolint:gosec // built from the table lists above, never from input
		if err != nil {
			failed = append(failed, fmt.Errorf("remove marked container %s: %w", id, err))
			continue
		}
		if affected, err := result.RowsAffected(); err == nil {
			removed += int(affected)
		}
	}
	return removed, errors.Join(failed...)
}
