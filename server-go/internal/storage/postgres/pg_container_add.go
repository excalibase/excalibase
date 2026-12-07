package postgres

import (
	"context"
	"errors"
	"fmt"

	"github.com/excalibase/provisioning-poc/internal/storage"
)

// RecordAddFailure keeps why the container's last add of a database failed (EXC-943). See storage.ProjectWriter.
func (w *projectWriter) RecordAddFailure(ctx context.Context, containerID, reason string) error {
	if w.tx == nil {
		return storage.ErrV2WriteOutsideTransaction
	}
	res, err := w.tx.ExecContext(ctx, `
		UPDATE projects
		SET add_failure_reason = $2, add_failure_at = CASE WHEN $2 = '' THEN NULL ELSE now() END, updated_at = now()
		WHERE id = $1`, containerID, reason)
	if err != nil {
		return fmt.Errorf("record the failed add of %s: %w", containerID, err)
	}
	if changed, err := res.RowsAffected(); err != nil || changed == 0 {
		return errors.Join(storage.ErrContainerNotFound, err)
	}
	return nil
}
