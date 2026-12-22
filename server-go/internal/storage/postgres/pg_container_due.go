package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/excalibase/provisioning-poc/internal/storage"
)

// dueNativeContainersSQL lists native containers scheduled for deletion whose date has passed and that no
// database row points at. A container that holds a database is the database sweep's.
const dueNativeContainersSQL = `SELECT p.id FROM projects p WHERE p.native AND p.status = 'PENDING_DELETION' AND p.deletion_due_at IS NOT NULL AND p.deletion_due_at <= $1 AND NOT EXISTS (SELECT 1 FROM database_instances d WHERE d.container_id = p.id) ORDER BY p.id`

// lockDueContainerSQL locks one container only while it is still native, scheduled and past its date, so a
// restore that committed first, or a new date, leaves it alone.
const lockDueContainerSQL = `SELECT id FROM projects WHERE id = $1 AND native AND status = 'PENDING_DELETION' AND deletion_due_at IS NOT NULL AND deletion_due_at <= $2 FOR UPDATE`

var _ storage.DueContainerStore = (*Store)(nil)

// DueNativeContainers lists the containers the deletion sweep owes a removal. See storage.DueContainerStore.
func (s *Store) DueNativeContainers(ctx context.Context, now time.Time) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, dueNativeContainersSQL, now)
	if err != nil {
		return nil, fmt.Errorf("list due containers: %w", err)
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("read a due container: %w", err)
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// RemoveDueContainer removes one due container through the same removal a customer's delete of an empty
// project uses. See storage.DueContainerStore.
func (s *Store) RemoveDueContainer(ctx context.Context, id string, now time.Time, choice storage.BackupChoice) (bool, error) {
	removed := false
	err := s.WithV2Writer(ctx, func(w storage.ProjectWriter) error {
		writer, ok := w.(*projectWriter)
		if !ok {
			return fmt.Errorf("remove due container %s: unexpected writer %T", id, w)
		}
		var err error
		removed, err = writer.removeDueContainer(ctx, id, now, choice)
		return err
	})
	if err != nil {
		return false, err
	}
	return removed, nil
}

func (w *projectWriter) removeDueContainer(ctx context.Context, id string, now time.Time, choice storage.BackupChoice) (bool, error) {
	// The org lock first, as every delete of a container takes it, then the row.
	if err := w.lockOrgOfProject(ctx, id); err != nil {
		return false, err
	}
	var locked string
	err := w.tx.QueryRowContext(ctx, lockDueContainerSQL, id, now).Scan(&locked)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil // gone, restored or rescheduled since the list was read
	}
	if err != nil {
		return false, fmt.Errorf(whatFailed, "lock a due container", err)
	}
	// An app, site or database still pointing at the container makes the delete fail on its foreign key,
	// which removeLockedContainer answers as ErrContainerNotEmpty, as a customer's delete does.
	if err := w.removeLockedContainer(ctx, id, choice); err != nil {
		return false, err
	}
	return true, nil
}
