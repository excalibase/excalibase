package postgres

import (
	"database/sql"
	"errors"
	"fmt"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

const promoteRowSQL = `UPDATE database_instances SET kind = $2, source_project_id = NULL, username = $3, updated_at = now() WHERE project_id = $1`

// recordPromotionBackup files the backup settings the promoted database was set up with.
func recordPromotionBackup(tx *sql.Tx, projectID string, backup *storage.PromotionBackup) error {
	if backup == nil {
		return nil
	}
	if _, err := tx.Exec(`UPDATE database_instances SET backup_enabled = TRUE, backup_schedule = $2, backup_retention_days = $3 WHERE project_id = $1`,
		projectID, backup.Schedule, backup.RetentionDays); err != nil {
		return fmt.Errorf("record the backups of promoted replica %s: %w", projectID, err)
	}
	return nil
}

const (
	orgSlotLockSQL  = `SELECT pg_advisory_xact_lock($1, hashtext($2))`
	lockSlotsFormat = "lock org project slots: %w"
)

// PromoteReplica makes a running replica a standalone primary. See storage.ReplicaPromoter. The organisation's
// project-slot lock is taken first, as every create takes it, and the row is read FOR UPDATE under it, so the
// slot count, the checks and the write cannot interleave with another create, promotion or delete.
func (s *Store) PromoteReplica(projectID string, promotion storage.Promotion, maxProjects int) error {
	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("begin replica promotion: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck // rollback after a commit is a no-op

	orgID, err := projectOrg(tx, projectID)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(orgSlotLockSQL, orgProjectLimitLockSpace, orgID); err != nil {
		return fmt.Errorf(lockSlotsFormat, err)
	}
	if err := requirePromotable(tx, projectID); err != nil {
		return err
	}
	held, err := countOrgProjectSlots(tx, orgID, "")
	if err != nil {
		return err
	}
	if err := storage.CheckOrgProjectSlot(held, maxProjects); err != nil {
		return err
	}
	if _, err := tx.Exec(promoteRowSQL, projectID, string(domain.KindPrimary), promotion.OwnerUsername); err != nil {
		return fmt.Errorf("promote replica %s: %w", projectID, err)
	}
	if err := recordPromotionBackup(tx, projectID, promotion.Backup); err != nil {
		return err
	}
	return tx.Commit()
}

// requirePromotable reads the row FOR UPDATE and refuses one that is no replica or not running.
func requirePromotable(tx *sql.Tx, projectID string) error {
	var kind, status string
	err := tx.QueryRow(`SELECT kind, status FROM database_instances WHERE project_id = $1 FOR UPDATE`, projectID).Scan(&kind, &status)
	if errors.Is(err, sql.ErrNoRows) {
		return storage.ErrProjectNotFound
	}
	if err != nil {
		return fmt.Errorf("read replica %s: %w", projectID, err)
	}
	if kind != string(domain.KindReadReplica) {
		return fmt.Errorf("%w (%s)", storage.ErrNotAReplica, projectID)
	}
	if status != string(domain.StatusActive) {
		return fmt.Errorf("%w (%s is %s)", storage.ErrReplicaNotRunning, projectID, status)
	}
	return nil
}

var _ storage.ReplicaPromoter = (*Store)(nil)
