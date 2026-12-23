package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/planbudget"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/lib/pq"
)

// RecordDatabaseChoices writes a new database's create-time choices. See
// storage.ProjectDatabaseStore. The database is admitted against the org's
// budget here, at the start of the add, and the reservation is recorded in the
// same transaction, so two adds racing for the last of the budget cannot both
// pass: the second reads the first's reservation. A failed add gives it back
// when the project settles without a database again.
func (s *Store) RecordDatabaseChoices(inst *domain.DatabaseInstance, expected string) error {
	if expected == "" {
		return fmt.Errorf("%w: no expected status given for %s", storage.ErrProjectStatusChanged, inst.ProjectID)
	}
	ctx := context.Background()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin database choices: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck // rollback after a commit is a no-op
	if err := s.recordChoices(ctx, tx, inst, expected); err != nil {
		return err
	}
	return tx.Commit()
}

// recordChoices admits the database being added and writes its choices into the project's database-less row,
// in the caller's transaction.
func (s *Store) recordChoices(ctx context.Context, tx *sql.Tx, inst *domain.DatabaseInstance, expected string) error {
	parameters, err := encodeParameters(inst.Parameters)
	if err != nil {
		return err
	}
	perCopy, copies, err := s.admitAddedDatabase(ctx, tx, inst, expected)
	if err != nil {
		return err
	}
	res, err := tx.ExecContext(ctx, `
		UPDATE database_instances
		SET documentdb = $2, storage_class = $3, parameters = $4, storage_size = $5, updated_at = now(),
		    reserved_cpu_milli = $8, reserved_memory_bytes = $9, reserved_disk_bytes = $10, reserved_copies = $11,
		    copies = COALESCE($12, copies)
		WHERE project_id = $1 AND no_database AND status = $6 AND status <> ALL($7)`,
		inst.ProjectID, inst.DocumentDB, inst.StorageClass, parameters, inst.StorageSize,
		expected, pq.Array(deletionStatuses), perCopy.CPUMilli, perCopy.MemoryBytes, perCopy.DiskBytes, copies, copiesOfRow(inst))
	if err != nil {
		return fmt.Errorf("record database choices: %w", err)
	}
	return s.explainNoDatabaseWrite(res, inst.ProjectID, expected)
}

// ActivateAddedDatabase writes the row and records its database in one
// transaction. See storage.ProjectDatabaseStore. The row is written first, so
// the locks are taken in the order every other update takes them.
func (s *Store) ActivateAddedDatabase(inst *domain.DatabaseInstance, expected string) error {
	if expected == "" {
		return fmt.Errorf("%w: no expected status given for %s", storage.ErrProjectStatusChanged, inst.ProjectID)
	}
	added := inst.Clone()
	added.NoDatabase = false // the reservation admitted for this database stays
	return s.update(added, expected, func(tx *sql.Tx) error { return recordDatabaseAdded(tx, inst.ProjectID) })
}

func recordDatabaseAdded(tx *sql.Tx, projectID string) error {
	res, err := tx.Exec(`UPDATE database_instances SET no_database = FALSE WHERE project_id = $1 AND no_database`, projectID)
	if err != nil {
		return fmt.Errorf("record the added database: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if affected == 0 {
		return fmt.Errorf(refusedNameFormat, storage.ErrProjectHasDatabase, projectID)
	}
	return nil
}

type rowsAffecter interface{ RowsAffected() (int64, error) }

func (s *Store) explainNoDatabaseWrite(res rowsAffecter, projectID, expected string) error {
	affected, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if affected > 0 {
		return nil
	}
	var noDatabase bool
	if err := s.db.QueryRow(`SELECT no_database FROM database_instances WHERE project_id = $1`, projectID).Scan(&noDatabase); err == nil && !noDatabase {
		return fmt.Errorf("%w: %s", storage.ErrProjectHasDatabase, projectID)
	}
	return s.explainRefusedUpdate(projectID, expected)
}

// admitAddedDatabase admits the database an add is about to create and returns
// the size it reserves. A project that already holds a reservation (a retry of
// the same add) is not charged twice.
func (s *Store) admitAddedDatabase(ctx context.Context, tx *sql.Tx, inst *domain.DatabaseInstance, status string) (planbudget.Size, int64, error) {
	orgID, err := projectOrg(tx, inst.ProjectID)
	if err != nil {
		return planbudget.Size{}, 0, err
	}
	perCopy, copies, err := tierReservation(ctx, tx, inst.Tier, inst.StorageSize, copiesOfRow(inst))
	if err != nil {
		if s.budget.Active(ctx) {
			return planbudget.Size{}, 0, err
		}
		log.Printf("WARN: plan budget: %s is left unrecorded while the budget is off: %v", inst.ProjectID, err)
		return planbudget.Size{}, 0, nil
	}
	adding := planbudget.ReservedDatabase(planbudget.Database{Status: status, PerCopy: perCopy, Copies: copies})
	err = s.budget.Admit(ctx, tx, orgID, func(ctx context.Context) (planbudget.Size, error) {
		row, err := readReservedRow(ctx, tx, inst.ProjectID)
		if err != nil || row.copies > 0 {
			return planbudget.Size{}, err
		}
		return adding, nil
	})
	return perCopy, copies, err
}

// ReopenFailedForDatabase turns a failed project into one without a database.
// See storage.ProjectDatabaseStore. The plan reservation is cleared with it, so
// the add that follows is admitted against the org's budget as a new database.
func (s *Store) ReopenFailedForDatabase(projectID string, tier domain.TierType, maxProjects int) error {
	if maxProjects <= 0 {
		res, err := reopenFailedRow(s.db, projectID, tier)
		if err != nil {
			return err
		}
		return s.explainReopenRefused(res, projectID)
	}
	return s.reopenFailedWithinOrgLimit(projectID, tier, maxProjects)
}

// reopenFailedWithinOrgLimit reopens the project only while its organisation has a free slot. A FAILED project
// holds none (EXC-1096) and the reopened one does, so the write is admitted under the org's slot lock, the way a
// create is: the count is taken before and after, and a write that raises it past the limit is rolled back.
func (s *Store) reopenFailedWithinOrgLimit(projectID string, tier domain.TierType, maxProjects int) error {
	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("begin reopen of failed project: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck // rollback after a commit is a no-op

	orgID, err := projectOrg(tx, projectID)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(orgSlotLockSQL, orgProjectLimitLockSpace, orgID); err != nil {
		return fmt.Errorf(lockSlotsFormat, err)
	}
	before, err := countOrgProjectSlots(tx, orgID, projectID)
	if err != nil {
		return err
	}
	res, err := reopenFailedRow(tx, projectID, tier)
	if err != nil {
		return err
	}
	if err := s.explainReopenRefused(res, projectID); err != nil {
		return err
	}
	if err := admitSlotRaise(tx, orgID, projectID, before, maxProjects); err != nil {
		return err
	}
	return tx.Commit()
}

// reopenFailedRow is the write of ReopenFailedForDatabase.
func reopenFailedRow(q execQuerier, projectID string, tier domain.TierType) (sql.Result, error) {
	res, err := q.Exec(`
		UPDATE database_instances SET
			status = 'ACTIVE', current_stage = 'COMPLETED', current_step = '', no_database = TRUE, tier = $2,
			host = '', read_only_host = '', port = NULL, database_name = '', username = '',
			ssl_mode = '', pooler_host = '', metrics_endpoint = '',
			reserved_copies = 0, updated_at = now()
		WHERE project_id = $1 AND status = 'FAILED' AND NOT no_database AND status <> ALL($3)`,
		projectID, tier, pq.Array(deletionStatuses))
	if err != nil {
		return nil, fmt.Errorf("reopen failed project: %w", err)
	}
	return res, nil
}

// ReturnReopenedToFailed undoes ReopenFailedForDatabase. See storage.ProjectDatabaseStore.
func (s *Store) ReturnReopenedToFailed(projectID string) error {
	res, err := s.db.Exec(`
		UPDATE database_instances SET
			status = 'FAILED', current_stage = 'FAILED', current_step = '', no_database = FALSE,
			reserved_copies = 0, updated_at = now()
		WHERE project_id = $1 AND status = 'ACTIVE' AND no_database AND failure_reason <> '' AND status <> ALL($2)`,
		projectID, pq.Array(deletionStatuses))
	if err != nil {
		return fmt.Errorf("return reopened project to failed: %w", err)
	}
	return s.explainReopenRefused(res, projectID)
}

// explainReopenRefused says why a reopen or return changed no row.
func (s *Store) explainReopenRefused(res rowsAffecter, projectID string) error {
	affected, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if affected > 0 {
		return nil
	}
	var exists bool
	if err := s.db.QueryRow(`SELECT EXISTS (SELECT 1 FROM database_instances WHERE project_id = $1)`, projectID).Scan(&exists); err != nil {
		return fmt.Errorf("read project: %w", err)
	}
	if !exists {
		return storage.ErrProjectNotFound
	}
	if err := s.explainRefusedUpdate(projectID, ""); !errors.Is(err, storage.ErrProjectNotFound) {
		return err
	}
	return fmt.Errorf("%w: %s is not in the state this change starts from", storage.ErrProjectStatusChanged, projectID)
}
