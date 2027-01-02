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

// Project containers (EXC-764 R2). Reads go to the pool; writes only happen
// inside WithV2Writer, whose transaction tells the mirror triggers of the
// previous binary to stand aside.

const projectColumns = `id, org_id, owner_id, name, namespace, status, deletion_scheduled_at, deletion_due_at,
	coalesce(legacy_id, ''), created_at, updated_at, deleted_at, native, add_failure_reason, add_failure_at`

// errContainerIDTaken is a primary key clash: a minted id is minted again, a given one is refused.
var errContainerIDTaken = fmt.Errorf("%w: id taken", storage.ErrContainerExists)

// serviceBackupsContainerKey is the foreign key from a service backup to its container.
const serviceBackupsContainerKey = "service_backups_container_id_fkey"

// whatFailed wraps an error with the step that failed.
const whatFailed = "%s: %w"

const (
	mintAttempts       = 5
	projectsPrimaryKey = "projects_pkey"
)

func scanProject(row rowScanner) (*domain.Project, error) {
	var project domain.Project
	var status string
	err := row.Scan(&project.ID, &project.OrgID, &project.OwnerID, &project.Name, &project.Namespace, &status,
		&project.DeletionScheduledAt, &project.DeletionDueAt, &project.LegacyID, &project.CreatedAt, &project.UpdatedAt, &project.DeletedAt,
		&project.Native, &project.AddFailureReason, &project.AddFailureAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, storage.ErrContainerNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("read project container: %w", err)
	}
	project.Status = domain.ProjectStatus(status)
	return &project, nil
}

const findProjectSQL = `SELECT id, org_id, owner_id, name, namespace, status, deletion_scheduled_at, deletion_due_at,
	coalesce(legacy_id, ''), created_at, updated_at, deleted_at, native, add_failure_reason, add_failure_at FROM projects WHERE id = $1`

// FindProject reads one container.
func (s *Store) FindProject(ctx context.Context, id string) (*domain.Project, error) {
	return scanProject(s.db.QueryRowContext(ctx, findProjectSQL, id))
}

// ProjectForDatabase reads the container that holds a database.
func (s *Store) ProjectForDatabase(ctx context.Context, databaseID string) (*domain.Project, error) {
	return scanProject(s.db.QueryRowContext(ctx, `SELECT p.id, p.org_id, p.owner_id, p.name, p.namespace, p.status,
		p.deletion_scheduled_at, p.deletion_due_at, coalesce(p.legacy_id, ''), p.created_at, p.updated_at, p.deleted_at,
		p.native, p.add_failure_reason, p.add_failure_at
		FROM projects p JOIN database_instances d ON d.container_id = p.id WHERE d.project_id = $1`, databaseID))
}

const projectsOfOrgSQL = `SELECT id, org_id, owner_id, name, namespace, status, deletion_scheduled_at, deletion_due_at,
	coalesce(legacy_id, ''), created_at, updated_at, deleted_at, native, add_failure_reason, add_failure_at FROM projects WHERE org_id = $1 ORDER BY created_at, id`

// ProjectsOfOrg lists an org's containers, oldest first.
func (s *Store) ProjectsOfOrg(ctx context.Context, orgID string) ([]domain.Project, error) {
	rows, err := s.db.QueryContext(ctx, projectsOfOrgSQL, orgID)
	if err != nil {
		return nil, fmt.Errorf("list project containers: %w", err)
	}
	defer rows.Close()
	var projects []domain.Project
	for rows.Next() {
		project, err := scanProject(rows)
		if err != nil {
			return nil, err
		}
		projects = append(projects, *project)
	}
	return projects, rows.Err()
}

// DatabaseHomes maps every database to the container that holds it and the org it is in, in one read, for a list
// decided by the container of each item.
func (s *Store) DatabaseHomes(ctx context.Context) (map[string]storage.DatabaseHome, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT project_id, container_id, org_id FROM database_instances WHERE container_id IS NOT NULL`)
	if err != nil {
		return nil, fmt.Errorf("read the containers of the databases: %w", err)
	}
	defer rows.Close()
	homes := map[string]storage.DatabaseHome{}
	for rows.Next() {
		var databaseID string
		var home storage.DatabaseHome
		if err := rows.Scan(&databaseID, &home.ContainerID, &home.OrgID); err != nil {
			return nil, fmt.Errorf("read the containers of the databases: %w", err)
		}
		homes[databaseID] = home
	}
	return homes, rows.Err()
}

// DatabasesInProject counts the database rows that point at a container.
func (s *Store) DatabasesInProject(ctx context.Context, projectID string) (int, error) {
	var count int
	if err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM database_instances WHERE container_id = $1`, projectID).Scan(&count); err != nil {
		return 0, fmt.Errorf("count databases of %s: %w", projectID, err)
	}
	return count, nil
}

// ServicesOfProject lists the databases, apps and sites that point at a container.
func (s *Store) ServicesOfProject(ctx context.Context, projectID string) ([]domain.ProjectService, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT kind, id, name, status, no_database FROM (
			SELECT 'database' AS kind, project_id AS id, project_name AS name, status, created_at, no_database FROM database_instances WHERE container_id = $1
			UNION ALL
			SELECT 'app', id, name, status, created_at, FALSE FROM apps WHERE container_id = $1
			UNION ALL
			SELECT 'site', id, name, '' , created_at, FALSE FROM sites WHERE container_id = $1
		) services ORDER BY created_at, id`, projectID)
	if err != nil {
		return nil, fmt.Errorf("list services of %s: %w", projectID, err)
	}
	defer rows.Close()
	services := []domain.ProjectService{}
	for rows.Next() {
		var service domain.ProjectService
		if err := rows.Scan(&service.Kind, &service.ID, &service.Name, &service.Status, &service.NoDatabase); err != nil {
			return nil, fmt.Errorf("read a service of %s: %w", projectID, err)
		}
		services = append(services, service)
	}
	return services, rows.Err()
}

// ServicesOfOrg lists what every container of an org holds, each in ServicesOfProject's order.
func (s *Store) ServicesOfOrg(ctx context.Context, orgID string) (map[string][]domain.ProjectService, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT services.container_id, kind, services.id, services.name, services.status, no_database FROM (
			SELECT container_id, 'database' AS kind, project_id AS id, project_name AS name, status, created_at, no_database FROM database_instances
			UNION ALL
			SELECT container_id, 'app', id, name, status, created_at, FALSE FROM apps
			UNION ALL
			SELECT container_id, 'site', id, name, '', created_at, FALSE FROM sites
		) services JOIN projects p ON p.id = services.container_id
		WHERE p.org_id = $1 ORDER BY services.created_at, services.id`, orgID)
	if err != nil {
		return nil, fmt.Errorf("list services of org %s: %w", orgID, err)
	}
	defer rows.Close()
	services := map[string][]domain.ProjectService{}
	for rows.Next() {
		var container string
		var service domain.ProjectService
		if err := rows.Scan(&container, &service.Kind, &service.ID, &service.Name, &service.Status, &service.NoDatabase); err != nil {
			return nil, fmt.Errorf("read a service of org %s: %w", orgID, err)
		}
		services[container] = append(services[container], service)
	}
	return services, rows.Err()
}

// WithV2Writer runs fn in one transaction, with the mirror triggers told to
// stand aside, and commits when fn returns nil.
func (s *Store) WithV2Writer(ctx context.Context, fn func(storage.ProjectWriter) error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin v2 write: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck // rollback after a commit is a no-op
	if _, err := tx.ExecContext(ctx, `SELECT set_config('excalibase.writer', 'v2', true)`); err != nil {
		return fmt.Errorf("mark the v2 writer: %w", err)
	}
	writer := &projectWriter{store: s, tx: tx}
	if err := fn(writer); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	for _, key := range writer.addedDatabases {
		s.notifyAliasChange(key)
	}
	return nil
}

// BareProjectWriter is a writer with no transaction: every write is refused.
func (s *Store) BareProjectWriter() storage.ProjectWriter { return &projectWriter{store: s} }

type projectWriter struct {
	store *Store
	tx    *sql.Tx
	// addedDatabases are the keys inserted in this transaction; the alias listener hears of them
	// once it commits, never before, or a lookup in between would cache the miss again.
	addedDatabases []string
}

func (w *projectWriter) CreateProject(ctx context.Context, project *domain.Project) error {
	if w.tx == nil {
		return storage.ErrV2WriteOutsideTransaction
	}
	// The lock DeleteOrg takes: a delete that began first has removed the org
	// (the insert is refused), and one that begins after waits for this commit.
	if err := lockOrgProjectSlots(ctx, w.tx, project.OrgID); err != nil {
		return fmt.Errorf("lock the org before creating a container: %w", err)
	}
	minted := project.ID == ""
	for attempt := 0; attempt < mintAttempts; attempt++ {
		if minted {
			if err := w.tx.QueryRowContext(ctx, `SELECT container_mint_id()`).Scan(&project.ID); err != nil {
				return fmt.Errorf("mint a container id: %w", err)
			}
		}
		err := w.insertProject(ctx, project)
		if !minted || !errors.Is(err, errContainerIDTaken) {
			return err
		}
	}
	return fmt.Errorf("mint a container id: %d minted ids were taken", mintAttempts)
}

func (w *projectWriter) CreateProjectWithinLimit(ctx context.Context, project *domain.Project, maxProjects int) error {
	if w.tx == nil {
		return storage.ErrV2WriteOutsideTransaction
	}
	if err := lockOrgProjectSlots(ctx, w.tx, project.OrgID); err != nil {
		return fmt.Errorf("lock the org before creating a container: %w", err)
	}
	held, err := countOrgProjectSlots(w.tx, project.OrgID, "")
	if err != nil {
		return err
	}
	if err := storage.CheckOrgProjectSlot(held, maxProjects); err != nil {
		return err
	}
	return w.CreateProject(ctx, project)
}

func (w *projectWriter) insertProject(ctx context.Context, project *domain.Project) error {
	status := project.Status
	if status == "" {
		status = domain.ProjectActive
	}
	// A savepoint, so a refused insert leaves the transaction usable for a retry.
	if _, err := w.tx.ExecContext(ctx, `SAVEPOINT insert_project`); err != nil {
		return err
	}
	err := w.tx.QueryRowContext(ctx, `INSERT INTO projects (id, org_id, owner_id, name, namespace, status, deletion_scheduled_at, deletion_due_at, legacy_id)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, NULLIF($9, ''))
		RETURNING created_at, updated_at`,
		project.ID, project.OrgID, project.OwnerID, project.Name, project.Namespace, string(status),
		project.DeletionScheduledAt, project.DeletionDueAt, project.LegacyID).Scan(&project.CreatedAt, &project.UpdatedAt)
	if err != nil {
		if _, rollbackErr := w.tx.ExecContext(ctx, `ROLLBACK TO SAVEPOINT insert_project`); rollbackErr != nil {
			return fmt.Errorf("roll back the refused insert: %w", errors.Join(rollbackErr, err))
		}
		var pqErr *pq.Error
		if errors.As(err, &pqErr) && string(pqErr.Code) == uniqueViolation {
			if pqErr.Constraint == projectsPrimaryKey {
				return errContainerIDTaken
			}
			return storage.ErrContainerExists
		}
		return fmt.Errorf("create project container: %w", err)
	}
	project.Status = status
	_, err = w.tx.ExecContext(ctx, `RELEASE SAVEPOINT insert_project`)
	return err
}

func (w *projectWriter) UpdateProject(ctx context.Context, project *domain.Project) error {
	if w.tx == nil {
		return storage.ErrV2WriteOutsideTransaction
	}
	res, err := w.tx.ExecContext(ctx, `UPDATE projects SET org_id = $2, owner_id = $3, name = $4, namespace = $5, status = $6,
		deletion_scheduled_at = $7, deletion_due_at = $8, deleted_at = $9, updated_at = now() WHERE id = $1`,
		project.ID, project.OrgID, project.OwnerID, project.Name, project.Namespace, string(project.Status),
		project.DeletionScheduledAt, project.DeletionDueAt, project.DeletedAt)
	return requireRow(res, err, "update project container")
}

func (w *projectWriter) DeleteProject(ctx context.Context, id string) error {
	if w.tx == nil {
		return storage.ErrV2WriteOutsideTransaction
	}
	if err := w.refuseWhileBackupsRemain(ctx, id); err != nil {
		return err
	}
	if err := w.clearPauseRows(ctx, id); err != nil {
		return err
	}
	if err := w.clearMetricRows(ctx, id); err != nil {
		return err
	}
	if err := removeContainerRows(w.tx, id); err != nil {
		return err
	}
	res, err := w.tx.ExecContext(ctx, `DELETE FROM projects WHERE id = $1`, id)
	var violated *pq.Error
	if errors.As(err, &violated) && violated.Code == "23503" && violated.Constraint == serviceBackupsContainerKey {
		return storage.ErrContainerHasBackups // a backup slipped in after the check: the same typed refusal, not a 500
	}
	return requireRow(res, err, "delete project container")
}

func (w *projectWriter) DeleteEmptyProject(ctx context.Context, id string, choice storage.BackupChoice) error {
	if w.tx == nil {
		return storage.ErrV2WriteOutsideTransaction
	}
	// The org lock is the one every add of a database takes, so the emptiness check and the delete
	// cannot interleave with an add that commits between them.
	if err := w.lockOrgOfProject(ctx, id); err != nil {
		return err
	}
	// The row lock waits for any transaction that is adding a backup (its foreign key holds the row), so
	// the backups are read after the lock and a racing one is moved with the rest instead of failing the delete.
	var empty string
	err := w.tx.QueryRowContext(ctx, lockEmptyContainerSQL, id).Scan(&empty)
	if err == nil {
		return w.removeLockedContainer(ctx, id, choice)
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf(whatFailed, "delete empty project container", err)
	}
	var exists bool
	if err := w.tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM projects WHERE id = $1)`, id).Scan(&exists); err != nil {
		return fmt.Errorf(whatFailed, "delete empty project container", err)
	}
	if exists {
		return storage.ErrContainerNotEmpty
	}
	return storage.ErrContainerNotFound
}

// removeLockedContainer deletes a container whose row this transaction holds and that holds no service.
func (w *projectWriter) removeLockedContainer(ctx context.Context, id string, choice storage.BackupChoice) error {
	if err := w.retainServiceBackups(ctx, id, choice); err != nil {
		return err
	}
	if err := w.clearPauseRows(ctx, id); err != nil {
		return err
	}
	if err := w.clearMetricRows(ctx, id); err != nil {
		return err
	}
	if err := removeContainerRows(w.tx, id); err != nil {
		return err
	}
	_, err := w.tx.ExecContext(ctx, deleteContainerSQL, id)
	var violated *pq.Error
	if errors.As(err, &violated) && violated.Code == "23503" {
		return storage.ErrContainerNotEmpty // something still names the container
	}
	return err
}

// clearPauseRows removes a container's credit pause records. They mean nothing once the container
// is gone, and the foreign key would refuse the delete while one remained. It runs in the delete's
// own transaction, so a refused or failed delete rolls it back and leaves them as they were.
func (w *projectWriter) clearPauseRows(ctx context.Context, containerID string) error {
	if _, err := w.tx.ExecContext(ctx, `DELETE FROM service_pauses WHERE container_id = $1`, containerID); err != nil {
		return fmt.Errorf(whatFailed, "clear the pause rows of a project container", err)
	}
	return nil
}

// clearMetricRows removes a container's service metric samples: derived readings of services that
// are gone. Like the pause rows, they go in the delete's own transaction.
func (w *projectWriter) clearMetricRows(ctx context.Context, containerID string) error {
	if _, err := w.tx.ExecContext(ctx, `DELETE FROM service_metrics WHERE container_id = $1`, containerID); err != nil {
		return fmt.Errorf(whatFailed, "clear the metric samples of a project container", err)
	}
	return nil
}

// refuseWhileBackupsRemain stops a delete while a service backup record belongs to the container.
// The record points at stored objects only the backup path may purge, so it is never deleted here:
// the container stays until retention or an explicit backup delete has cleared them, as the sweep
// already waits for. A backup added between this check and the delete still hits the foreign key, which DeleteProject maps to the same refusal.
func (w *projectWriter) refuseWhileBackupsRemain(ctx context.Context, containerID string) error {
	var remain bool
	if err := w.tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM service_backups WHERE container_id = $1)`, containerID).Scan(&remain); err != nil {
		return fmt.Errorf(whatFailed, "look for the service backups of a project container", err)
	}
	if remain {
		return storage.ErrContainerHasBackups
	}
	return nil
}

// lockOrgOfProject takes the org's slot lock for the org that owns the container; a missing
// container takes none and is left for the caller's delete to report.
func (w *projectWriter) lockOrgOfProject(ctx context.Context, id string) error {
	var orgID string
	err := w.tx.QueryRowContext(ctx, `SELECT org_id FROM projects WHERE id = $1`, id).Scan(&orgID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf(whatFailed, "read the container's org", err)
	}
	if err := lockOrgProjectSlots(ctx, w.tx, orgID); err != nil {
		return fmt.Errorf("lock the org before deleting a container: %w", err)
	}
	return nil
}

func requireRow(res sql.Result, err error, what string) error {
	if err != nil {
		return fmt.Errorf(whatFailed, what, err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf(whatFailed, what, err)
	}
	if affected == 0 {
		return storage.ErrContainerNotFound
	}
	return nil
}

// InsertDatabase writes the database row inside its container.
func (w *projectWriter) InsertDatabase(ctx context.Context, inst *domain.DatabaseInstance, projectID string) error {
	if w.tx == nil {
		return storage.ErrV2WriteOutsideTransaction
	}
	if err := lockOrgProjectSlots(ctx, w.tx, inst.OrgID); err != nil {
		return fmt.Errorf("lock the org before adding a database: %w", err)
	}
	if err := w.store.admitInsert(ctx, w.tx, inst, projectID); err != nil {
		return err
	}
	w.addedDatabases = append(w.addedDatabases, inst.ProjectID)
	return nil
}

// UpdateDatabase admits what the change grows (a paused database that resumes
// takes its CPU and memory back) under the org lock, then writes the row.
func (w *projectWriter) UpdateDatabase(ctx context.Context, inst *domain.DatabaseInstance) error {
	if w.tx == nil {
		return storage.ErrV2WriteOutsideTransaction
	}
	orgID, err := projectOrg(w.tx, inst.ProjectID)
	if err != nil {
		return err
	}
	samples := w.store.samplesSteps(ctx, orgID)
	if err := lockOrgProjectSlots(ctx, w.tx, orgID); err != nil {
		return fmt.Errorf("lock the org before updating a database: %w", err)
	}
	if err := w.store.admitStatusChange(ctx, w.tx, orgID, inst); err != nil {
		return err
	}
	if err := updateInstance(w.tx, inst, ""); err != nil {
		return err
	}
	if samples {
		w.store.sampleInStep(ctx, w.tx, orgID)
	}
	return nil
}

// lockOrgProjectSlots takes the per-org lock project creation and org deletion share.
func lockOrgProjectSlots(ctx context.Context, tx *sql.Tx, orgID string) error {
	const lock = `SELECT pg_advisory_xact_lock($1, hashtext($2))`
	_, err := tx.ExecContext(ctx, lock, orgProjectLimitLockSpace, orgID)
	return err
}

// ContainerHoldsReplica says whether a database of the container is a read replica.
func (s *Store) ContainerHoldsReplica(ctx context.Context, containerID string) (bool, error) {
	var holds bool
	if err := s.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM database_instances WHERE container_id = $1 AND kind = 'READ_REPLICA')`, containerID).Scan(&holds); err != nil {
		return false, fmt.Errorf("check %s for read replicas: %w", containerID, err)
	}
	return holds, nil
}

var _ storage.ContainerReplicaChecker = (*Store)(nil)

var _ storage.DatabaseHomeReader = (*Store)(nil)
