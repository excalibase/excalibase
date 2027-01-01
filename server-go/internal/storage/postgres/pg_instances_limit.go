package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/lib/pq"
)

// orgProjectLimitLockSpace namespaces the per-organisation advisory lock the
// limit is enforced under. Postgres keeps two-integer advisory locks in a key
// space of their own, separate from the single-bigint locks the schedulers
// lead on, so this cannot collide with them.
const orgProjectLimitLockSpace = 421

// execQuerier is the part of *sql.DB and *sql.Tx the org-limit queries use, so
// the count can run either inside the admitting transaction or on its own.
type execQuerier interface {
	Exec(query string, args ...interface{}) (sql.Result, error)
	Query(query string, args ...interface{}) (*sql.Rows, error)
	QueryRow(query string, args ...interface{}) *sql.Row
}

// CreateWithinOrgLimit inserts the project only while its organisation has a
// free slot. See storage.InstanceStore.
//
// Counting and inserting in one transaction is not enough on its own: at READ
// COMMITTED neither transaction sees the other's uncommitted row, so two
// concurrent creates would both count the same free slot and both commit. The
// transaction therefore takes an advisory lock keyed on the organisation
// first. The lock is held to commit (pg_advisory_xact_lock releases at end of
// transaction, on rollback too), so the second create blocks until the first
// row is committed and visible, then counts it. Locking on a value rather than
// a row means an organisation with no row of its own — a self-hosted install,
// a fresh tenant — is serialized just the same.
func (s *Store) CreateWithinOrgLimit(inst *domain.DatabaseInstance, maxProjects int) error {
	if maxProjects <= 0 || inst.IsReadReplica() {
		return s.Create(inst)
	}
	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("begin org project limit transaction: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck // rollback after a commit is a no-op

	if _, err := tx.Exec(`SELECT pg_advisory_xact_lock($1, hashtext($2))`,
		orgProjectLimitLockSpace, inst.OrgID); err != nil {
		return fmt.Errorf("lock org project slots: %w", err)
	}
	held, err := countOrgProjectSlots(tx, inst.OrgID, inst.ProjectID)
	if err != nil {
		return err
	}
	if err := storage.CheckOrgProjectSlot(held, maxProjects); err != nil {
		return err
	}
	if err := s.admitInsert(context.Background(), tx, inst, ""); err != nil {
		return err
	}
	return s.announceCreated(inst, tx.Commit())
}

// UpdateIfStatusWithinOrgLimit writes a project back into a slot-holding
// status only while its organisation has a free slot. See
// storage.InstanceStore. It takes the advisory lock CreateWithinOrgLimit takes,
// so a restore and a create for the last slot are serialized, and the status
// is read after the lock so the count sees whatever the other one committed.
func (s *Store) UpdateIfStatusWithinOrgLimit(inst *domain.DatabaseInstance, expected string, maxProjects int) error {
	if expected == "" {
		return fmt.Errorf("%w: no expected status given for %s", storage.ErrProjectStatusChanged, inst.ProjectID)
	}
	if maxProjects <= 0 || inst.IsReadReplica() || !storage.HoldsOrgProjectSlot(inst.Status) {
		return s.update(inst, expected)
	}
	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("begin org project limit transaction: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck // rollback after a commit is a no-op

	ctx := context.Background()
	orgID, err := projectOrg(tx, inst.ProjectID)
	if err != nil {
		return err
	}
	samples := s.samplesSteps(ctx, orgID)
	if err := s.writeWithinOrgLimit(ctx, tx, inst, expected, maxProjects); err != nil {
		return err
	}
	if samples && expected != inst.Status {
		s.sampleInStep(ctx, tx, orgID)
	}
	return tx.Commit()
}

var _ storage.OrgSlotWriteChecker = (*Store)(nil)

// CheckUpdateWithinOrgLimit runs UpdateIfStatusWithinOrgLimit and rolls it back, so the early answer and the
// write follow one rule. See storage.OrgSlotWriteChecker.
func (s *Store) CheckUpdateWithinOrgLimit(ctx context.Context, inst *domain.DatabaseInstance, expected string, maxProjects int) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("check the org project slot: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck // nothing is kept
	return s.writeWithinOrgLimit(ctx, tx, inst.Clone(), expected, maxProjects)
}

// writeWithinOrgLimit is the write of UpdateIfStatusWithinOrgLimit inside the caller's transaction.
func (s *Store) writeWithinOrgLimit(ctx context.Context, tx *sql.Tx, inst *domain.DatabaseInstance, expected string, maxProjects int) error {
	orgID, err := projectOrg(tx, inst.ProjectID)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(`SELECT pg_advisory_xact_lock($1, hashtext($2))`,
		orgProjectLimitLockSpace, orgID); err != nil {
		return fmt.Errorf("lock org project slots: %w", err)
	}
	if err := guardDeletionWrite(ctx, tx, inst); err != nil {
		return err
	}
	before, err := countOrgProjectSlots(tx, orgID, inst.ProjectID)
	if err != nil {
		return err
	}
	if err := s.admitStatusChange(ctx, tx, orgID, inst); err != nil {
		return err
	}
	if err := updateInstance(tx, inst, expected); err != nil {
		return err
	}
	if err := mirrorContainer(tx, inst.ProjectID); err != nil {
		return err
	}
	return admitSlotRaise(tx, orgID, inst.ProjectID, before, maxProjects)
}

// projectOrg reads the organisation a stored project belongs to.
func projectOrg(q execQuerier, projectID string) (string, error) {
	var orgID string
	err := q.QueryRow(`SELECT COALESCE(org_id, '') FROM database_instances WHERE project_id = $1`, projectID).Scan(&orgID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", storage.ErrProjectNotFound
	}
	if err != nil {
		return "", fmt.Errorf("read project org: %w", err)
	}
	return orgID, nil
}

// admitSlotRaise refuses a write that took a slot the organisation does not have. It runs after the write,
// inside the transaction that holds the org's lock, and compares the count with the one before it: a row that
// was already counted (a FAILED database whose project also runs an app) takes no new slot and passes whatever
// the count, and one that was not (a FAILED project retried, a project coming back from its grace period)
// needs a free one. The caller rolls back on an error.
func admitSlotRaise(q execQuerier, orgID, projectID string, before, maxProjects int) error {
	after, err := countOrgProjectSlots(q, orgID, projectID)
	if err != nil {
		return err
	}
	if after <= before {
		return nil
	}
	return storage.CheckOrgProjectSlot(before, maxProjects)
}

// CountOrgProjects reports how many of the organisation's projects hold a
// slot. See storage.InstanceStore.
func (s *Store) CountOrgProjects(orgID string) (int, error) {
	return countOrgProjectSlots(s.db, orgID, "")
}

// OrgSlotHolders lists the projects CountOrgProjects counts, by name and
// status. See storage.OrgSlotHolderStore.
func (s *Store) OrgSlotHolders(orgID string) ([]storage.SlotHolder, error) {
	return orgSlotHolders(s.db, orgID, "")
}

// orgSlotHoldersSQL is the one rule for what holds a slot of an organisation. The count and the list the
// refusal names are both read from it, so they cannot disagree. It reads, in order:
//   - the org's project containers (a project is one slot however many databases it holds), except one that
//     holds only read replicas, and except a failed project: a container whose primary databases all FAILED
//     and that holds no app and no site (owner decision 21 Dec 2026, EXC-1096); the status shown is the
//     oldest primary database's, empty when it has none. A FAILED database that has a major upgrade run on
//     file was live: only a live project can be upgraded, and a failed upgrade is the one write that leaves a
//     once-live row FAILED. It still holds the customer's data and our resources, so it keeps its slot;
//   - a database with no live container of its org to count it still holds a slot itself, so a failed or
//     stale sync never frees one (a FAILED database is not one, unless it was live: see above);
//   - one row for each restore into a new project still running whose copy does not hold a slot itself: that
//     restore took its slot when it was submitted (EXC-639), for the organisation recorded on the job.
//
// $5 is the project registering, whose own hold is not counted against it. The non-slot statuses are
// excluded in SQL so the read never loads a row, let alone every instance on the platform. It is one plain
// literal on purpose: no part of it is built from input.
const orgSlotHoldersSQL = `
	SELECT c.name,
	       COALESCE((SELECT CASE WHEN o.no_database AND o.status = 'ACTIVE' THEN '' ELSE o.status END FROM database_instances o
	                 WHERE o.container_id = c.id AND o.kind <> 'READ_REPLICA'
	                 ORDER BY o.created_at, o.project_id LIMIT 1), '')
	FROM projects c
	WHERE c.org_id = $1 AND c.deleted_at IS NULL AND c.status <> ALL($6)
	  -- A container holding only read replicas holds no slot; one that also holds a primary does.
	  AND NOT (EXISTS (SELECT 1 FROM database_instances r WHERE r.container_id = c.id AND r.kind = 'READ_REPLICA')
	           AND NOT EXISTS (SELECT 1 FROM database_instances o WHERE o.container_id = c.id AND o.kind <> 'READ_REPLICA'))
	  -- A failed project holds no slot; one that also runs an app or a site is in use and keeps it.
	  AND NOT (EXISTS (SELECT 1 FROM database_instances f WHERE f.container_id = c.id AND f.kind <> 'READ_REPLICA')
	           AND NOT EXISTS (SELECT 1 FROM database_instances f WHERE f.container_id = c.id AND f.kind <> 'READ_REPLICA'
	                           AND (f.status <> $7 OR EXISTS (SELECT 1 FROM database_major_upgrades u WHERE u.project_id = f.project_id)))
	           AND NOT EXISTS (SELECT 1 FROM apps a WHERE a.container_id = c.id)
	           AND NOT EXISTS (SELECT 1 FROM sites s WHERE s.container_id = c.id))
	UNION ALL
	SELECT COALESCE(d.project_name, ''), CASE WHEN d.no_database AND d.status = 'ACTIVE' THEN '' ELSE d.status END
	FROM database_instances d
	WHERE d.org_id = $1 AND d.kind <> 'READ_REPLICA'
	  AND (d.status <> ALL($2) OR (d.status = $7 AND EXISTS (SELECT 1 FROM database_major_upgrades u WHERE u.project_id = d.project_id)))
	  AND NOT EXISTS (SELECT 1 FROM projects p
	                  WHERE p.id = d.container_id AND p.org_id = d.org_id AND p.deleted_at IS NULL AND p.status <> ALL($6))
	UNION ALL
	SELECT COALESCE(j.new_project_name, ''), $8 FROM restore_jobs j
	WHERE j.org_id = $1 AND j.status = $3 AND j.mode = $4
	  AND j.new_project_id <> $5
	  AND NOT EXISTS (SELECT 1 FROM database_instances t WHERE t.project_id = j.new_project_id AND t.status <> ALL($2))`

const readOrgProjectsFormat = "read org projects: %w"

// orgSlotHolders reads one organisation's slot-holding projects (see orgSlotHoldersSQL).
func orgSlotHolders(q execQuerier, orgID, forProject string) ([]storage.SlotHolder, error) {
	rows, err := q.Query(orgSlotHoldersSQL,
		orgID, pq.Array(storage.NonSlotStatuses()),
		domain.RestoreStatusRunning, domain.RestoreModeNewProject, forProject,
		pq.Array(storage.NonSlotContainerStatuses()), string(domain.StageFailed), string(domain.StatusRestoring))
	if err != nil {
		return nil, fmt.Errorf(readOrgProjectsFormat, err)
	}
	defer rows.Close()
	var holders []storage.SlotHolder
	for rows.Next() {
		var holder storage.SlotHolder
		if err := rows.Scan(&holder.Name, &holder.Status); err != nil {
			return nil, fmt.Errorf(readOrgProjectsFormat, err)
		}
		holders = append(holders, holder)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf(readOrgProjectsFormat, err)
	}
	return holders, nil
}

// countOrgProjectSlots counts one organisation's slot-holding projects: the
// rows of orgSlotHoldersSQL.
func countOrgProjectSlots(q execQuerier, orgID, forProject string) (int, error) {
	holders, err := orgSlotHolders(q, orgID, forProject)
	if err != nil {
		return 0, fmt.Errorf("count org projects: %w", err)
	}
	return len(holders), nil
}
