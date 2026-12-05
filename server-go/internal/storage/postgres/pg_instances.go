package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/lib/pq"
)

// uniqueViolation is the SQLSTATE Postgres raises when an INSERT hits a unique
// or primary-key constraint.
const uniqueViolation = "23505"

// Create registers a new project. A project id already in the table is a
// conflict, never an overwrite: the row belongs to whoever registered it and
// repointing it would move a live tenant's database to another org.
func (s *Store) Create(inst *domain.DatabaseInstance) error {
	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("begin project create: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck // rollback after a commit is a no-op
	// Under the lock an org delete takes, so a project cannot land in an org
	// that is being deleted (EXC-760).
	if _, err := tx.Exec(`SELECT pg_advisory_xact_lock($1, hashtext($2))`,
		orgProjectLimitLockSpace, inst.OrgID); err != nil {
		return fmt.Errorf("lock org project slots: %w", err)
	}
	if err := s.admitInsert(context.Background(), tx, inst, ""); err != nil {
		return err
	}
	return s.announceCreated(inst, tx.Commit())
}

// announceCreated passes a create's result on, telling the alias listener when it landed.
func (s *Store) announceCreated(inst *domain.DatabaseInstance, err error) error {
	if err == nil {
		s.notifyAliasChange(inst.ProjectID)
	}
	return err
}

// insertInstance writes the row through the given executor, so the same INSERT
// serves a plain Create and the org-limit transaction in pg_instances_limit.go. A row made
// without a container (the legacy path) gets the container it shares an id with; the v2 writer
// names the container it adds the database to.
func insertInstance(q execQuerier, inst *domain.DatabaseInstance, containerID string) error {
	parameters, err := encodeParameters(inst.Parameters)
	if err != nil {
		return err
	}
	if err := domain.ValidateReplicaKind(inst); err != nil {
		return err
	}
	if inst.IsReadReplica() {
		if err := requireReplicaSource(q, inst); err != nil {
			return err
		}
	}
	if containerID != "" {
		if err := requireOneKindPerContainer(q, inst, containerID); err != nil {
			return err
		}
	}
	if containerID == "" {
		containerID, err = ensureContainer(q, newContainer{projectID: inst.ProjectID, orgID: inst.OrgID, ownerID: inst.OwnerID, name: inst.ProjectName, namespace: inst.Namespace, status: inst.Status, created: flexTimePtr(inst.CreatedAt)})
		if err != nil {
			return err
		}
	}
	mode := inst.DeploymentMode
	if mode == "" {
		mode = domain.ModeK8s
	}
	_, err = q.Exec(`
		INSERT INTO database_instances (
			project_id, project_name, org_id, owner_id, database_type, tier, namespace,
			deployment_mode,
			host, read_only_host, port, database_name, username,
			deletion_protection, pooler_enabled, pooler_host, ssl_mode,
			webhook_url, postgres_version, documentdb, tags,
			status, current_stage, current_step, failure_reason, failure_stage, failure_step, rollback_log,
			deletion_step, deletion_error, deletion_delete_backups,
			network_policy_enabled,
			maintenance_window, maintenance_window_duration_min, auto_minor_version_upgrade,
			backup_enabled, backup_schedule, backup_retention_days,
			metrics_endpoint, grafana_dashboard_url,
			restored_from_project_id, restored_from_backup_id,
			last_active_at, last_xact_count, pause_reason,
			pause_attempts, pause_last_attempt_at, pause_backup_id, pause_backup_at,
			created_at, updated_at, last_health_check,
			storage_class, parameters,
			deletion_scheduled_at, deletion_due_at, storage_size, no_database, mysql_version, copies, container_id,
			cluster_name, vault_key, cdc_key, backup_prefix, secret_prefix, host_label, kind, source_project_id
		) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,$20,$21,$22,$23,$24,$25,$26,$27,$28,$29,$30,$31,$32,$33,$34,$35,$36,$37,$38,$39,$40,$41,$42,$43,$44,$45,$46,$47,$48,$49,$50,$51,$52,$53,$54,$55,$56,$57,$58,$59,$60,$61,$62,$63,$64,$65,$66,$67,$68,$69)`,
		inst.ProjectID, inst.ProjectName, inst.OrgID, inst.OwnerID, inst.DBType, inst.Tier, inst.Namespace,
		mode,
		inst.Host, inst.ReadOnlyHost, inst.Port, inst.DatabaseName, inst.Username,
		derefBool(inst.DeletionProtection), derefBool(inst.PoolerEnabled), inst.PoolerHost, inst.SSLMode,
		inst.WebhookURL, inst.PostgresVersion, inst.DocumentDB, inst.Tags,
		inst.Status, inst.CurrentStage, inst.CurrentStep, inst.FailureReason, inst.FailureStage, inst.FailureStep, inst.RollbackLog,
		inst.DeletionStep, inst.DeletionError, inst.DeletionDeleteBackups,
		derefBool(inst.NetworkPolicyEnabled),
		inst.MaintenanceWindow, inst.MaintenanceWindowDurationMinutes, derefBoolOr(inst.AutoMinorVersionUpgrade, true),
		derefBool(inst.BackupEnabled), inst.BackupSchedule, inst.BackupRetentionDays,
		inst.MetricsEndpoint, inst.GrafanaDashboardURL,
		inst.RestoredFromProjectID, inst.RestoredFromBackupID,
		flexTimePtr(inst.LastActiveAt), inst.LastXactCount, inst.PauseReason,
		inst.PauseAttempts, flexTimePtr(inst.PauseLastAttemptAt),
		inst.PauseBackupID, flexTimePtr(inst.PauseBackupAt),
		flexTimePtr(inst.CreatedAt), flexTimePtr(inst.UpdatedAt), flexTimePtr(inst.LastHealthCheck),
		inst.StorageClass, parameters,
		inst.DeletionScheduledAt, inst.DeletionDueAt, inst.StorageSize, inst.NoDatabase, inst.MySQLVersion, inst.Copies,
		containerID,
		infraNameArg(inst.Infra.ClusterName), infraNameArg(inst.Infra.VaultKey), infraNameArg(inst.Infra.CDCKey),
		infraNameArg(inst.Infra.BackupPrefix), infraNameArg(inst.Infra.SecretPrefix), infraNameArg(inst.Infra.HostLabel),
		inst.KindOrDefault(), nullString(inst.SourceProjectID),
	)
	var pqErr *pq.Error
	if errors.As(err, &pqErr) && string(pqErr.Code) == uniqueViolation {
		return storage.ErrProjectExists
	}
	return err
}

// Update persists changes to an existing project. project_id, org_id and
// documentdb are absent from the SET list on purpose: a project's identity,
// its owning org and whether its database carries DocumentDB are all fixed at
// creation. No update path can move a tenant's database, and none can claim a
// project runs an extension its cluster never preloaded the libraries for
// (EXC-409). storage_class and parameters are left out for the same reason:
// they are what the cluster was created with.
func (s *Store) Update(inst *domain.DatabaseInstance) error {
	return s.update(inst, "")
}

// UpdateIfStatus is Update with one more predicate in the same statement:
// the row must still hold the status this operation last wrote. It is the
// backstop behind the lifecycle lease — even a leasing bug cannot land
// PAUSED on a project something else has moved, because the UPDATE itself
// matches no row.
func (s *Store) UpdateIfStatus(inst *domain.DatabaseInstance, expected string) error {
	if expected == "" {
		return fmt.Errorf("%w: no expected status given for %s",
			storage.ErrProjectStatusChanged, inst.ProjectID)
	}
	return s.update(inst, expected)
}

// RecordRollbackRetry writes what a rollback retry found. See
// storage.InstanceStore.
func (s *Store) RecordRollbackRetry(projectID, rollbackLog, failureReason, expected string) error {
	if expected == "" {
		return fmt.Errorf("%w: no expected status given for %s", storage.ErrProjectStatusChanged, projectID)
	}
	res, err := s.db.Exec(`
		UPDATE database_instances SET rollback_log = $2, failure_reason = $3, updated_at = now()
		WHERE project_id = $1 AND status = $4 AND status <> ALL($5)`,
		projectID, rollbackLog, failureReason, expected, pq.Array(deletionStatuses))
	if err != nil {
		return fmt.Errorf("record rollback retry: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if affected == 0 {
		return s.explainRefusedUpdate(projectID, expected)
	}
	return nil
}

// UpdateParametersIfStatus rewrites the recorded tenant parameters. See
// storage.ProjectParametersStore.
func (s *Store) UpdateParametersIfStatus(projectID string, parameters map[string]string, expected string) error {
	if expected == "" {
		return fmt.Errorf("%w: no expected status given for %s", storage.ErrProjectStatusChanged, projectID)
	}
	encoded, err := encodeParameters(parameters)
	if err != nil {
		return err
	}
	res, err := s.db.Exec(`
		UPDATE database_instances SET parameters = $2, updated_at = now()
		WHERE project_id = $1 AND status = $3 AND status <> ALL($4)`,
		projectID, encoded, expected, pq.Array(deletionStatuses))
	if err != nil {
		return fmt.Errorf("update project parameters: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if affected == 0 {
		return s.explainRefusedUpdate(projectID, expected)
	}
	return nil
}

// UpdateStorageSizeIfStatus records the project's disk. See
// storage.ProjectDiskStore. Growing the disk is admitted against the org's
// budget under the org lock; shrinking, which puts a refused growth back, always passes.
func (s *Store) UpdateStorageSizeIfStatus(projectID, size, expected string) error {
	if expected == "" {
		return fmt.Errorf("%w: no expected status given for %s", storage.ErrProjectStatusChanged, projectID)
	}
	ctx := context.Background()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin project disk update: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck // rollback after a commit is a no-op
	if s.budget.Active(ctx) {
		if err := s.admitDiskChange(ctx, tx, projectID, size); err != nil {
			return err
		}
	}
	res, err := tx.ExecContext(ctx, `
		UPDATE database_instances SET storage_size = $2, updated_at = now()
		WHERE project_id = $1 AND status = $3 AND status <> ALL($4)`,
		projectID, size, expected, pq.Array(deletionStatuses))
	if err != nil {
		return fmt.Errorf("update project disk: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if affected == 0 {
		return explainRefusedUpdate(tx, projectID, expected)
	}
	return tx.Commit()
}

// update writes the row. expectedStatus empty means "any status the door
// allows"; a non-empty one additionally pins the write to that status.
func (s *Store) update(inst *domain.DatabaseInstance, expectedStatus string) error {
	ctx := context.Background()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin project update: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck // rollback after a commit is a no-op
	// With the plan budget on, the growth the change causes is admitted under the org lock first:
	// a paused database that resumes takes its CPU and memory back.
	if s.budget.Active(ctx) {
		orgID, err := projectOrg(tx, inst.ProjectID)
		if err != nil {
			return err
		}
		if err := s.admitStatusChange(ctx, tx, orgID, inst); err != nil {
			return err
		}
	}
	if err := updateInstance(tx, inst, expectedStatus); err != nil {
		return err
	}
	if err := mirrorContainer(tx, inst.ProjectID); err != nil {
		return err
	}
	return tx.Commit()
}

// updateInstance is the general update on either the store's pool or an open
// transaction, so a write admitted under the org lock lands inside it.
func updateInstance(q execQuerier, inst *domain.DatabaseInstance, expectedStatus string) error {
	mode := inst.DeploymentMode
	if mode == "" {
		mode = domain.ModeK8s
	}
	res, err := q.Exec(`
		UPDATE database_instances SET
			project_name = $2,
			owner_id = $3,
			database_type = $4,
			tier = $5,
			namespace = $6,
			deployment_mode = $7,
			host = $8,
			read_only_host = $9,
			port = $10,
			database_name = $11,
			username = $12,
			deletion_protection = $13,
			pooler_enabled = $14,
			pooler_host = $15,
			ssl_mode = $16,
			webhook_url = $17,
			postgres_version = $18,
			tags = $19,
			status = $20,
			current_stage = $21,
			current_step = $22,
			failure_reason = $23,
			failure_stage = $24,
			failure_step = $25,
			rollback_log = $26,
			network_policy_enabled = $27,
			maintenance_window = $28,
			maintenance_window_duration_min = $29,
			auto_minor_version_upgrade = $30,
			backup_enabled = $31,
			backup_schedule = $32,
			backup_retention_days = $33,
			metrics_endpoint = $34,
			grafana_dashboard_url = $35,
			restored_from_project_id = $36,
			restored_from_backup_id = $37,
			last_active_at = $38,
			last_xact_count = $39,
			pause_reason = $40,
			updated_at = $41,
			last_health_check = $42,
			deletion_step = $43,
			deletion_error = $44,
			pause_attempts = $46,
			pause_last_attempt_at = $47,
			pause_backup_id = $49,
			pause_backup_at = $50,
			deletion_delete_backups = $51,
			deletion_scheduled_at = $52,
			deletion_due_at = $53,
			mysql_version = $54
		WHERE project_id = $1 AND status <> ALL($45)
		  AND ($48 = '' OR status = $48)`,
		inst.ProjectID, inst.ProjectName, inst.OwnerID, inst.DBType, inst.Tier, inst.Namespace,
		mode,
		inst.Host, inst.ReadOnlyHost, inst.Port, inst.DatabaseName, inst.Username,
		derefBool(inst.DeletionProtection), derefBool(inst.PoolerEnabled), inst.PoolerHost, inst.SSLMode,
		inst.WebhookURL, inst.PostgresVersion, inst.Tags,
		inst.Status, inst.CurrentStage, inst.CurrentStep, inst.FailureReason, inst.FailureStage, inst.FailureStep, inst.RollbackLog,
		derefBool(inst.NetworkPolicyEnabled),
		inst.MaintenanceWindow, inst.MaintenanceWindowDurationMinutes, derefBoolOr(inst.AutoMinorVersionUpgrade, true),
		derefBool(inst.BackupEnabled), inst.BackupSchedule, inst.BackupRetentionDays,
		inst.MetricsEndpoint, inst.GrafanaDashboardURL,
		inst.RestoredFromProjectID, inst.RestoredFromBackupID,
		flexTimePtr(inst.LastActiveAt), inst.LastXactCount, inst.PauseReason,
		flexTimePtr(inst.UpdatedAt), flexTimePtr(inst.LastHealthCheck),
		inst.DeletionStep, inst.DeletionError,
		pq.Array(deletionStatuses),
		inst.PauseAttempts, flexTimePtr(inst.PauseLastAttemptAt),
		expectedStatus,
		inst.PauseBackupID, flexTimePtr(inst.PauseBackupAt),
		inst.DeletionDeleteBackups, inst.DeletionScheduledAt, inst.DeletionDueAt,
		inst.MySQLVersion,
	)
	if err != nil {
		return err
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if affected == 0 {
		return explainRefusedUpdate(q, inst.ProjectID, expectedStatus)
	}
	return releaseSettledReservation(q, inst)
}

// deletionStatuses are the statuses a general Update may not write over. The
// predicate lives in the UPDATE itself so the door holds across control-plane
// replicas and across any caller, not only the ones that remember to check.
var deletionStatuses = []string{string(domain.StatusDeleting), string(domain.StatusBackupsPendingDelete)}

// explainRefusedUpdate turns "no rows matched" into the reason: either the row
// is gone, or a teardown owns it.
func (s *Store) explainRefusedUpdate(projectID, expectedStatus string) error {
	return explainRefusedUpdate(s.db, projectID, expectedStatus)
}

func explainRefusedUpdate(q execQuerier, projectID, expectedStatus string) error {
	var status string
	err := q.QueryRow(`SELECT status FROM database_instances WHERE project_id = $1`, projectID).Scan(&status)
	if errors.Is(err, sql.ErrNoRows) {
		return storage.ErrProjectNotFound
	}
	if err != nil {
		return fmt.Errorf("read project status: %w", err)
	}
	if domain.IsDeletionStatus(status) {
		return fmt.Errorf("%w: %s", storage.ErrProjectDeleting, projectID)
	}
	if expectedStatus != "" && status != expectedStatus {
		return fmt.Errorf("%w: %s is %s, expected %s",
			storage.ErrProjectStatusChanged, projectID, status, expectedStatus)
	}
	return storage.ErrProjectNotFound
}

// BeginDeletion claims the project for teardown in one conditional write. See
// storage.InstanceStore.
func (s *Store) BeginDeletion(projectID string, deleteBackups *bool) (bool, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return false, fmt.Errorf("begin deletion claim: %w", err)
	}
	defer tx.Rollback()

	var status string
	var recorded, replica bool
	var lastMoved time.Time
	err = tx.QueryRow(`
		SELECT status, deletion_delete_backups, COALESCE(updated_at, created_at, to_timestamp(0)), kind = 'READ_REPLICA'
		FROM database_instances WHERE project_id = $1 FOR UPDATE`,
		projectID).Scan(&status, &recorded, &lastMoved, &replica)
	if errors.Is(err, sql.ErrNoRows) {
		return false, storage.ErrProjectNotFound
	}
	if err != nil {
		return false, fmt.Errorf("lock project row: %w", err)
	}
	if err := storage.CheckNotBuilding(projectID, status, replica, lastMoved, time.Now()); err != nil {
		return false, err
	}
	if err := refuseWhileReplicasStream(tx, projectID); err != nil {
		return false, err
	}

	effective, err := effectiveBackupIntent(projectID, status, recorded, deleteBackups)
	if err != nil {
		return false, err
	}
	if _, err := tx.Exec(`
		UPDATE database_instances
		SET status = $2, current_stage = $2, deletion_step = '', deletion_error = '',
		    deletion_delete_backups = $3, updated_at = NOW()
		WHERE project_id = $1`,
		projectID, string(domain.StatusDeleting), effective); err != nil {
		return false, fmt.Errorf("claim project for deletion: %w", err)
	}
	if err := mirrorContainer(tx, projectID); err != nil {
		return false, err
	}
	return effective, tx.Commit()
}

// refuseWhileReplicasStream is the check that makes the delete guard hold against a replica create racing
// the claim: it runs under the source's row lock, where a replica that committed first is visible.
func refuseWhileReplicasStream(q execQuerier, projectID string) error {
	var streaming bool
	if err := q.QueryRow(`SELECT EXISTS (SELECT 1 FROM database_instances WHERE kind = 'READ_REPLICA' AND source_project_id = $1)`,
		projectID).Scan(&streaming); err != nil {
		return fmt.Errorf("check for replicas: %w", err)
	}
	if streaming {
		return fmt.Errorf("%w (%s)", storage.ErrSourceHasReplicas, projectID)
	}
	return nil
}

// effectiveBackupIntent resolves the backup decision now in force from what
// the row records and what this caller asked for.
func effectiveBackupIntent(projectID, status string, recorded bool, requested *bool) (bool, error) {
	switch {
	case requested == nil:
		return recorded, nil
	case *requested:
		return true, nil
	case recorded && domain.IsDeletionStatus(status):
		return false, fmt.Errorf("%w: %s", storage.ErrBackupPurgeAlreadyConfirmed, projectID)
	default:
		return false, nil
	}
}

// RecordDeletionFailure stores how far a teardown got. See
// storage.InstanceStore.
func (s *Store) RecordDeletionFailure(projectID string, status domain.ProvisioningStage, step, reason string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("begin record deletion failure: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck // rollback after a commit is a no-op
	res, err := tx.Exec(`
		UPDATE database_instances
		SET status = $2, current_stage = $2, deletion_step = $3, deletion_error = $4,
		    failure_reason = CASE WHEN $2 = $5 THEN $4 ELSE failure_reason END,
		    updated_at = NOW()
		WHERE project_id = $1 AND status = ANY($6)`,
		projectID, string(status), step, reason,
		string(domain.StatusBackupsPendingDelete), pq.Array(deletionStatuses))
	if err != nil {
		return fmt.Errorf("record deletion failure: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if affected == 0 {
		return fmt.Errorf("%w: %s", storage.ErrProjectNotDeleting, projectID)
	}
	if err := mirrorContainer(tx, projectID); err != nil {
		return err
	}
	return tx.Commit()
}

// RecordRestoreInterrupted leaves the reason a restore stopped on the target
// project. The status predicate is the safety: only a row that is still
// RESTORING is touched, so this can never revive a project, never disturb a
// restore that finished, and never race a teardown.
func (s *Store) RecordRestoreInterrupted(projectID, step, reason string) error {
	res, err := s.db.Exec(`
		UPDATE database_instances
		SET current_step = $2, failure_reason = $3, updated_at = NOW()
		WHERE project_id = $1 AND status = $4`,
		projectID, step, reason, string(domain.StatusRestoring))
	if err != nil {
		return fmt.Errorf("record restore interruption: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if affected == 0 {
		return fmt.Errorf("%w: %s", storage.ErrProjectNotRestoring, projectID)
	}
	return nil
}

// RecordPauseAttempt counts a pause that is about to be tried. The status
// predicate is the one-way door: a project under teardown, or one whose
// restore has not been confirmed, is never touched by a retry counter.
func (s *Store) RecordPauseAttempt(projectID string, at time.Time) (int, error) {
	var attempts int
	err := s.db.QueryRow(`
		UPDATE database_instances
		SET pause_attempts = pause_attempts + 1, pause_last_attempt_at = $2, updated_at = $2
		WHERE project_id = $1 AND NOT (status = ANY($3))
		RETURNING pause_attempts`,
		projectID, at, pq.Array(notServableStatuses)).Scan(&attempts)
	if err == sql.ErrNoRows {
		return 0, fmt.Errorf("%w: %s", storage.ErrProjectNotPausable, projectID)
	}
	if err != nil {
		return 0, fmt.Errorf("record pause attempt: %w", err)
	}
	return attempts, nil
}

// notServableStatuses mirrors domain.IsNotServable for the SQL predicate.
var notServableStatuses = []string{
	string(domain.StatusDeleting),
	string(domain.StatusBackupsPendingDelete),
	string(domain.StatusRestoring),
	string(domain.StatusPendingDeletion),
}

// pgInstanceColumns is the select list its scanner reads, in order.
// The queries spell it out as one literal; query_text_test pins them to it.
const pgInstanceColumns = `
	project_id, project_name, org_id, owner_id, database_type, tier, namespace,
	deployment_mode,
	host, read_only_host, port, database_name, username,
	deletion_protection, pooler_enabled, pooler_host, ssl_mode,
	webhook_url, postgres_version, documentdb, tags,
	status, current_stage, current_step, failure_reason, failure_stage, failure_step, rollback_log,
	deletion_step, deletion_error, deletion_delete_backups,
	network_policy_enabled,
	maintenance_window, maintenance_window_duration_min, auto_minor_version_upgrade,
	backup_enabled, backup_schedule, backup_retention_days,
	metrics_endpoint, grafana_dashboard_url,
	restored_from_project_id, restored_from_backup_id,
	last_active_at, last_xact_count, pause_reason,
	pause_attempts, pause_last_attempt_at, pause_backup_id, pause_backup_at,
	created_at, updated_at, last_health_check,
	storage_class, parameters,
	deletion_scheduled_at, deletion_due_at, storage_size, no_database, mysql_version, copies,
	cluster_name, vault_key, cdc_key, backup_prefix, secret_prefix, host_label, kind, source_project_id`

const (
	findInstanceByProjectIDSQL = `SELECT
	project_id, project_name, org_id, owner_id, database_type, tier, namespace,
	deployment_mode,
	host, read_only_host, port, database_name, username,
	deletion_protection, pooler_enabled, pooler_host, ssl_mode,
	webhook_url, postgres_version, documentdb, tags,
	status, current_stage, current_step, failure_reason, failure_stage, failure_step, rollback_log,
	deletion_step, deletion_error, deletion_delete_backups,
	network_policy_enabled,
	maintenance_window, maintenance_window_duration_min, auto_minor_version_upgrade,
	backup_enabled, backup_schedule, backup_retention_days,
	metrics_endpoint, grafana_dashboard_url,
	restored_from_project_id, restored_from_backup_id,
	last_active_at, last_xact_count, pause_reason,
	pause_attempts, pause_last_attempt_at, pause_backup_id, pause_backup_at,
	created_at, updated_at, last_health_check,
	storage_class, parameters,
	deletion_scheduled_at, deletion_due_at, storage_size, no_database, mysql_version, copies,
	cluster_name, vault_key, cdc_key, backup_prefix, secret_prefix, host_label, kind, source_project_id
	FROM database_instances WHERE project_id = $1`
	findAllInstancesSQL = `SELECT
	project_id, project_name, org_id, owner_id, database_type, tier, namespace,
	deployment_mode,
	host, read_only_host, port, database_name, username,
	deletion_protection, pooler_enabled, pooler_host, ssl_mode,
	webhook_url, postgres_version, documentdb, tags,
	status, current_stage, current_step, failure_reason, failure_stage, failure_step, rollback_log,
	deletion_step, deletion_error, deletion_delete_backups,
	network_policy_enabled,
	maintenance_window, maintenance_window_duration_min, auto_minor_version_upgrade,
	backup_enabled, backup_schedule, backup_retention_days,
	metrics_endpoint, grafana_dashboard_url,
	restored_from_project_id, restored_from_backup_id,
	last_active_at, last_xact_count, pause_reason,
	pause_attempts, pause_last_attempt_at, pause_backup_id, pause_backup_at,
	created_at, updated_at, last_health_check,
	storage_class, parameters,
	deletion_scheduled_at, deletion_due_at, storage_size, no_database, mysql_version, copies,
	cluster_name, vault_key, cdc_key, backup_prefix, secret_prefix, host_label, kind, source_project_id
	FROM database_instances`
	findInstancesByOwnerSQL = `SELECT
	project_id, project_name, org_id, owner_id, database_type, tier, namespace,
	deployment_mode,
	host, read_only_host, port, database_name, username,
	deletion_protection, pooler_enabled, pooler_host, ssl_mode,
	webhook_url, postgres_version, documentdb, tags,
	status, current_stage, current_step, failure_reason, failure_stage, failure_step, rollback_log,
	deletion_step, deletion_error, deletion_delete_backups,
	network_policy_enabled,
	maintenance_window, maintenance_window_duration_min, auto_minor_version_upgrade,
	backup_enabled, backup_schedule, backup_retention_days,
	metrics_endpoint, grafana_dashboard_url,
	restored_from_project_id, restored_from_backup_id,
	last_active_at, last_xact_count, pause_reason,
	pause_attempts, pause_last_attempt_at, pause_backup_id, pause_backup_at,
	created_at, updated_at, last_health_check,
	storage_class, parameters,
	deletion_scheduled_at, deletion_due_at, storage_size, no_database, mysql_version, copies,
	cluster_name, vault_key, cdc_key, backup_prefix, secret_prefix, host_label, kind, source_project_id
	FROM database_instances WHERE owner_id = $1`
	// findReplicasOfSQL is the replicas that stream from one source project, by id (EXC-956).
	findReplicasOfSQL = `SELECT
	project_id, project_name, org_id, owner_id, database_type, tier, namespace,
	deployment_mode,
	host, read_only_host, port, database_name, username,
	deletion_protection, pooler_enabled, pooler_host, ssl_mode,
	webhook_url, postgres_version, documentdb, tags,
	status, current_stage, current_step, failure_reason, failure_stage, failure_step, rollback_log,
	deletion_step, deletion_error, deletion_delete_backups,
	network_policy_enabled,
	maintenance_window, maintenance_window_duration_min, auto_minor_version_upgrade,
	backup_enabled, backup_schedule, backup_retention_days,
	metrics_endpoint, grafana_dashboard_url,
	restored_from_project_id, restored_from_backup_id,
	last_active_at, last_xact_count, pause_reason,
	pause_attempts, pause_last_attempt_at, pause_backup_id, pause_backup_at,
	created_at, updated_at, last_health_check,
	storage_class, parameters,
	deletion_scheduled_at, deletion_due_at, storage_size, no_database, mysql_version, copies,
	cluster_name, vault_key, cdc_key, backup_prefix, secret_prefix, host_label, kind, source_project_id
	FROM database_instances WHERE kind = 'READ_REPLICA' AND source_project_id = $1 ORDER BY project_id`
)

func (s *Store) FindByProjectID(projectID string) (*domain.DatabaseInstance, error) {
	return s.FindByProjectIDContext(context.Background(), projectID)
}

// FindByProjectIDContext is FindByProjectID that gives up when ctx ends, so a
// caller on the request path never waits on a full pool without a deadline.
func (s *Store) FindByProjectIDContext(ctx context.Context, projectID string) (*domain.DatabaseInstance, error) {
	row := s.db.QueryRowContext(ctx, findInstanceByProjectIDSQL, projectID)

	inst, err := scanInstanceFrom(row)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if err := storage.RequireInfraNames(inst, &s.infraNames); err != nil {
		return nil, err
	}
	return inst, nil
}

func (s *Store) FindAll() ([]*domain.DatabaseInstance, error) {
	rows, err := s.db.Query(findAllInstancesSQL)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	result := make([]*domain.DatabaseInstance, 0)
	for rows.Next() {
		inst, err := scanInstanceFrom(rows)
		if err != nil {
			return nil, err
		}
		result = append(result, inst)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate rows: %w", err)
	}
	rows.Close()
	return storage.ServableInstances(result, &s.infraNames), nil
}

// projectOwnedTables hold a project's configuration, grants and credentials.
// They are keyed by project_id without a foreign key, so removing the
// project row alone would leave them behind — settings and credentials naming a
// project id that a later project could be issued. Delete clears them in the
// same transaction as the row, so the project is gone or it is not.
//
// Deliberately excluded: the history tables (database_metrics, alerts,
// backup_records, migration_records, restore_jobs, audit_log), which record
// what happened rather than what the project can do.
var projectOwnedTables = []projectOwnedTable{
	{"project_cors_settings", `DELETE FROM project_cors_settings WHERE project_id = $1`},
	{"project_app_network", `DELETE FROM project_app_network WHERE project_id = $1`},
	{"edge_function_settings", `DELETE FROM edge_function_settings WHERE project_id = $1`},
	{"edge_functions", `DELETE FROM edge_functions WHERE project_id = $1`},
	{"edge_shared_files", `DELETE FROM edge_shared_files WHERE project_id = $1`},
	{"backup_schedules", `DELETE FROM backup_schedules WHERE project_id = $1`},
	{"due_work", `DELETE FROM due_work WHERE project_id = $1`},
	{"nats_credentials", `DELETE FROM nats_credentials WHERE project_id = $1`},
	{"storage_buckets", `DELETE FROM storage_buckets WHERE project_id = $1`}, // storage_objects cascade from these
	{"storage_quota", `DELETE FROM storage_quota WHERE project_id = $1`},
	{"access_tokens", `DELETE FROM access_tokens WHERE project_id = $1`},
	// Running counters, not history: a later project with this id starts from zero.
	{"request_metric_totals", `DELETE FROM request_metric_totals WHERE project_id = $1`},
	{"log_drains", `DELETE FROM log_drains WHERE project_id = $1`},
	// The retry cap's counter, not history: it means nothing once the project is gone.
	{"retry_attempts", `DELETE FROM retry_attempts WHERE project_id = $1`},
	// A backfill can be resumed, so a job left behind could run its statement against a later project with this id.
	{"backfill_jobs", `DELETE FROM backfill_jobs WHERE project_id = $1`},
}

// projectOwnedTable pairs a table with its constant delete statement.
type projectOwnedTable struct {
	name      string
	deleteSQL string
}

// deleteMembersOfLastDatabase removes the members of the container this database
// is the last one of. While a sibling database remains, the members are the
// container's and stay; a member row filed only under this project id goes with it.
func deleteMembersOfLastDatabase(tx *sql.Tx, projectID string) error {
	_, err := tx.Exec(`
		DELETE FROM project_members m
		WHERE (m.project_id = $1 AND m.container_id IS NULL)
		   OR (m.container_id = (SELECT container_id FROM database_instances WHERE project_id = $1)
		       AND NOT EXISTS (SELECT 1 FROM database_instances o
		                       WHERE o.container_id = m.container_id AND o.project_id <> $1))`, projectID)
	if err != nil {
		return fmt.Errorf("delete project_members rows: %w", err)
	}
	return refileMembersToSibling(tx, projectID)
}

// refileMembersToSibling moves the member rows that stayed under a deleted
// database's id to a surviving sibling, so no row names an id that is gone. A user
// the container already has on a sibling keeps that row; this one is dropped, since
// the primary key is (project_id, user_id) and the move would otherwise fail the delete.
func refileMembersToSibling(tx *sql.Tx, projectID string) error {
	if _, err := tx.Exec(`
		DELETE FROM project_members m
		WHERE m.project_id = $1 AND m.container_id IS NOT NULL
		  AND EXISTS (SELECT 1 FROM project_members x
		              WHERE x.container_id = m.container_id AND x.user_id = m.user_id AND x.project_id <> $1)`, projectID); err != nil {
		return fmt.Errorf("drop duplicate project_members rows: %w", err)
	}
	_, err := tx.Exec(`
		UPDATE project_members m SET project_id = (
			SELECT o.project_id FROM database_instances o
			WHERE o.container_id = m.container_id AND o.project_id <> $1
			ORDER BY o.project_id LIMIT 1)
		WHERE m.project_id = $1 AND m.container_id IS NOT NULL`, projectID)
	if err != nil {
		return fmt.Errorf("refile project_members rows: %w", err)
	}
	return nil
}

// Delete removes the project and everything filed under it.
func (s *Store) Delete(projectID string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("begin delete project: %w", err)
	}
	defer tx.Rollback()

	// The database row, then its container, as a member add locks them, so a delete and an add
	// (or two sibling deletes) see one another instead of each missing the other.
	var containerID sql.NullString
	if err := tx.QueryRow(`SELECT container_id FROM database_instances WHERE project_id = $1 FOR UPDATE`, projectID).Scan(&containerID); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("lock the database row of %s: %w", projectID, err)
	}
	if _, err := tx.Exec(`SELECT 1 FROM projects WHERE id = $1 FOR UPDATE`, containerID.String); err != nil {
		return fmt.Errorf("lock the container of %s: %w", projectID, err)
	}
	for _, table := range projectOwnedTables {
		if _, err := tx.Exec(table.deleteSQL, projectID); err != nil {
			return fmt.Errorf("delete %s rows: %w", table.name, err)
		}
	}
	if err := deleteMembersOfLastDatabase(tx, projectID); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM database_instances WHERE project_id = $1`, projectID); err != nil {
		return fmt.Errorf("delete project row: %w", err)
	}
	if containerID.Valid {
		if err := settleContainerAfterDelete(tx, projectID, containerID.String); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.notifyAliasChange(projectID)
	return nil
}

func (s *Store) FindByOwner(ownerID string) ([]*domain.DatabaseInstance, error) {
	rows, err := s.db.Query(findInstancesByOwnerSQL, ownerID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	result := make([]*domain.DatabaseInstance, 0)
	for rows.Next() {
		inst, err := scanInstanceFrom(rows)
		if err != nil {
			return nil, err
		}
		result = append(result, inst)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate rows: %w", err)
	}
	rows.Close()
	return storage.ServableInstances(result, &s.infraNames), nil
}

func scanInstanceFrom(s scanner) (*domain.DatabaseInstance, error) {
	var infra infraColumns
	var inst domain.DatabaseInstance
	var port sql.NullInt64
	var delProt, poolerEn, netPol, autoUpgrade, backupEn sql.NullBool
	var maintDur, backupRet sql.NullInt64
	var createdAt, updatedAt, lastHealth sql.NullTime
	var deployMode sql.NullString
	var lastActiveAt sql.NullTime
	var lastXactCount sql.NullInt64
	var pauseReason sql.NullString
	var pauseAttempts sql.NullInt64
	var pauseLastAttemptAt sql.NullTime
	var pauseBackupID sql.NullString
	var pauseBackupAt sql.NullTime
	var parameters []byte
	var copies sql.NullInt64
	var kind string
	var sourceProject sql.NullString
	var deletionScheduledAt, deletionDueAt sql.NullTime

	err := s.Scan(
		&inst.ProjectID, &inst.ProjectName, &inst.OrgID, &inst.OwnerID, &inst.DBType, &inst.Tier, &inst.Namespace,
		&deployMode,
		&inst.Host, &inst.ReadOnlyHost, &port, &inst.DatabaseName, &inst.Username,
		&delProt, &poolerEn, &inst.PoolerHost, &inst.SSLMode,
		&inst.WebhookURL, &inst.PostgresVersion, &inst.DocumentDB, &inst.Tags,
		&inst.Status, &inst.CurrentStage, &inst.CurrentStep, &inst.FailureReason, &inst.FailureStage, &inst.FailureStep, &inst.RollbackLog,
		&inst.DeletionStep, &inst.DeletionError, &inst.DeletionDeleteBackups,
		&netPol,
		&inst.MaintenanceWindow, &maintDur, &autoUpgrade,
		&backupEn, &inst.BackupSchedule, &backupRet,
		&inst.MetricsEndpoint, &inst.GrafanaDashboardURL,
		&inst.RestoredFromProjectID, &inst.RestoredFromBackupID,
		&lastActiveAt, &lastXactCount, &pauseReason,
		&pauseAttempts, &pauseLastAttemptAt, &pauseBackupID, &pauseBackupAt,
		&createdAt, &updatedAt, &lastHealth,
		&inst.StorageClass, &parameters,
		&deletionScheduledAt, &deletionDueAt, &inst.StorageSize, &inst.NoDatabase, &inst.MySQLVersion, &copies,
		&infra.cluster, &infra.vault, &infra.cdc, &infra.backup, &infra.secret, &infra.host,
		&kind, &sourceProject,
	)
	if err != nil {
		return nil, err
	}
	inst.Infra = infra.names()
	if inst.Parameters, err = decodeParameters(parameters); err != nil {
		return nil, fmt.Errorf("project %s: %w", inst.ProjectID, err)
	}
	if copies.Valid {
		recorded := int(copies.Int64)
		inst.Copies = &recorded
	}
	inst.Kind, inst.SourceProjectID = domain.DatabaseKind(kind), sourceProject.String

	nf := nullableInstanceFields{
		deployMode: deployMode, port: port,
		delProt: delProt, poolerEn: poolerEn, netPol: netPol,
		autoUpgrade: autoUpgrade, backupEn: backupEn,
		maintDur: maintDur, backupRet: backupRet,
		createdAt: createdAt, updatedAt: updatedAt, lastHealth: lastHealth,
		lastActiveAt: lastActiveAt, lastXactCount: lastXactCount,
		pauseReason:   pauseReason,
		pauseAttempts: pauseAttempts, pauseLastAttemptAt: pauseLastAttemptAt,
		pauseBackupID: pauseBackupID, pauseBackupAt: pauseBackupAt,
	}
	applyNullableInstanceFields(&inst, nf)
	inst.DeletionScheduledAt = nullTimePtr(deletionScheduledAt)
	inst.DeletionDueAt = nullTimePtr(deletionDueAt)

	if err := storage.CheckDeploymentMode(inst.ProjectID, inst.DeploymentMode); err != nil {
		return nil, err
	}
	return &inst, nil
}

// nullableInstanceFields groups the sql.Null* values scanned for an instance row
// so applyNullableInstanceFields can map them onto the domain struct in one pass.
type nullableInstanceFields struct {
	deployMode                       sql.NullString
	port, maintDur, backupRet        sql.NullInt64
	delProt, poolerEn, netPol        sql.NullBool
	autoUpgrade, backupEn            sql.NullBool
	createdAt, updatedAt, lastHealth sql.NullTime
	lastActiveAt                     sql.NullTime
	lastXactCount                    sql.NullInt64
	pauseReason                      sql.NullString
	pauseAttempts                    sql.NullInt64
	pauseLastAttemptAt               sql.NullTime
	pauseBackupID                    sql.NullString
	pauseBackupAt                    sql.NullTime
}

// applyNullableInstanceFields copies the valid nullable columns onto inst,
// applying the K8s default for an absent deployment mode.
func applyNullableInstanceFields(inst *domain.DatabaseInstance, nf nullableInstanceFields) {
	if nf.deployMode.Valid && nf.deployMode.String != "" {
		inst.DeploymentMode = domain.DeploymentMode(nf.deployMode.String)
	} else {
		inst.DeploymentMode = domain.ModeK8s
	}
	inst.Port = nullIntPtr(nf.port)
	inst.DeletionProtection = nullBoolPtr(nf.delProt)
	inst.PoolerEnabled = nullBoolPtr(nf.poolerEn)
	inst.NetworkPolicyEnabled = nullBoolPtr(nf.netPol)
	inst.AutoMinorVersionUpgrade = nullBoolPtr(nf.autoUpgrade)
	inst.BackupEnabled = nullBoolPtr(nf.backupEn)
	inst.MaintenanceWindowDurationMinutes = nullIntPtr(nf.maintDur)
	inst.BackupRetentionDays = nullIntPtr(nf.backupRet)
	inst.CreatedAt = nullFlexTime(nf.createdAt)
	inst.UpdatedAt = nullFlexTime(nf.updatedAt)
	inst.LastHealthCheck = nullFlexTime(nf.lastHealth)
	inst.LastActiveAt = nullFlexTime(nf.lastActiveAt)
	if nf.lastXactCount.Valid {
		inst.LastXactCount = nf.lastXactCount.Int64
	}
	if nf.pauseAttempts.Valid {
		inst.PauseAttempts = int(nf.pauseAttempts.Int64)
	}
	if nf.pauseLastAttemptAt.Valid {
		inst.PauseLastAttemptAt = &domain.FlexTime{Time: nf.pauseLastAttemptAt.Time}
	}
	if nf.pauseBackupID.Valid {
		inst.PauseBackupID = nf.pauseBackupID.String
	}
	if nf.pauseBackupAt.Valid {
		inst.PauseBackupAt = &domain.FlexTime{Time: nf.pauseBackupAt.Time}
	}
	if nf.pauseReason.Valid {
		inst.PauseReason = nf.pauseReason.String
	}
}

// nullBoolPtr / nullIntPtr / nullFlexTime map sql.Null* columns onto optional
// fields — nil when the column was NULL. They flatten what would otherwise be a
// long if-ladder in applyNullableInstanceFields, keeping its complexity low.
func nullBoolPtr(n sql.NullBool) *bool {
	if n.Valid {
		return boolPtr(n.Bool)
	}
	return nil
}

func nullIntPtr(n sql.NullInt64) *int {
	if n.Valid {
		v := int(n.Int64)
		return &v
	}
	return nil
}

func nullFlexTime(n sql.NullTime) *domain.FlexTime {
	if n.Valid {
		return &domain.FlexTime{Time: n.Time}
	}
	return nil
}

// encodeParameters stores no parameters as an empty object, never as null.
func encodeParameters(parameters map[string]string) ([]byte, error) {
	if len(parameters) == 0 {
		return []byte("{}"), nil
	}
	encoded, err := json.Marshal(parameters)
	if err != nil {
		return nil, fmt.Errorf("encode project parameters: %w", err)
	}
	return encoded, nil
}

func decodeParameters(raw []byte) (map[string]string, error) {
	var parameters map[string]string
	if err := json.Unmarshal(raw, &parameters); err != nil {
		return nil, fmt.Errorf("decode project parameters: %w", err)
	}
	if len(parameters) == 0 {
		return nil, nil
	}
	return parameters, nil
}

func nullTimePtr(n sql.NullTime) *time.Time {
	if !n.Valid {
		return nil
	}
	t := n.Time.UTC()
	return &t
}

// infraNameArg writes an unset name as NULL, so the insert trigger fills the
// project id derivation for a row written without names.
func infraNameArg(name string) any {
	if name == "" {
		return nil
	}
	return name
}

// requireOneKindPerContainer keeps a read replica out of a container that holds a primary and a
// primary out of a replica's: a replica's container holds no slot, so a mix would hide one.
func requireOneKindPerContainer(q execQuerier, inst *domain.DatabaseInstance, containerID string) error {
	var mixed bool
	err := q.QueryRow(`SELECT EXISTS (SELECT 1 FROM database_instances
		WHERE container_id = $1 AND project_id <> $2 AND (kind = 'READ_REPLICA') <> $3)`,
		containerID, inst.ProjectID, inst.IsReadReplica()).Scan(&mixed)
	if err != nil {
		return fmt.Errorf("check the container's databases: %w", err)
	}
	if mixed {
		return storage.ErrReplicaSharesContainer
	}
	return nil
}

// infraColumns are the stored names as the table holds them: a NULL or empty
// one is read as missing, never guessed.
type infraColumns struct{ cluster, vault, cdc, backup, secret, host sql.NullString }

func (c infraColumns) names() domain.InfraNames {
	return domain.InfraNames{
		ClusterName: c.cluster.String, VaultKey: c.vault.String, CDCKey: c.cdc.String,
		BackupPrefix: c.backup.String, SecretPrefix: c.secret.String, HostLabel: c.host.String,
	}
}

// ObserveInfraNames is told of every database whose stored infra names went
// missing (each time a read skips or refuses it) and when they are back. What
// was found before the observer arrived is reported to it at once.
func (s *Store) ObserveInfraNames(observer storage.InfraNamesObserver) {
	s.infraNames.Observe(observer)
}

// NamelessProjectIDs are the org's databases that reads skip because a stored
// infra name is missing or empty.
func (s *Store) NamelessProjectIDs(orgID string) ([]string, error) {
	rows, err := s.db.Query(`SELECT project_id FROM database_instances WHERE org_id = $1
		AND (COALESCE(cluster_name, '') = '' OR COALESCE(vault_key, '') = '' OR COALESCE(cdc_key, '') = ''
		  OR COALESCE(backup_prefix, '') = '' OR COALESCE(secret_prefix, '') = '' OR COALESCE(host_label, '') = '')
		ORDER BY project_id`, orgID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// FindReplicasOf lists the read replicas that stream from a source project, whatever their status.
func (s *Store) FindReplicasOf(sourceProjectID string) ([]*domain.DatabaseInstance, error) {
	rows, err := s.db.Query(findReplicasOfSQL, sourceProjectID)
	if err != nil {
		return nil, fmt.Errorf("list the replicas of %s: %w", sourceProjectID, err)
	}
	defer rows.Close()
	replicas := make([]*domain.DatabaseInstance, 0)
	for rows.Next() {
		inst, err := scanInstanceFrom(rows)
		if err != nil {
			return nil, fmt.Errorf("scan a replica of %s: %w", sourceProjectID, err)
		}
		replicas = append(replicas, inst)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate the replicas of %s: %w", sourceProjectID, err)
	}
	return replicas, nil
}

var _ storage.ReplicaReader = (*Store)(nil)

// requireReplicaSource keeps a replica to a source that exists, is a running primary and belongs to the
// replica's own organisation: the stream carries the source's data, so it never crosses organisations. The
// source row is read FOR SHARE, so a delete claiming it (which takes the row FOR UPDATE) waits for this
// transaction, and a source claimed first is no longer running here.
func requireReplicaSource(q execQuerier, inst *domain.DatabaseInstance) error {
	var sourceOrg, sourceKind, sourceStatus string
	err := q.QueryRow(`SELECT org_id, kind, status FROM database_instances WHERE project_id = $1 FOR SHARE`,
		inst.SourceProjectID).Scan(&sourceOrg, &sourceKind, &sourceStatus)
	if errors.Is(err, sql.ErrNoRows) {
		return storage.ErrReplicaSourceInvalid
	}
	if err != nil {
		return fmt.Errorf("check the replica's source: %w", err)
	}
	if sourceOrg != inst.OrgID || sourceKind == string(domain.KindReadReplica) || sourceStatus != string(domain.StatusActive) {
		return storage.ErrReplicaSourceInvalid
	}
	return nil
}

// CreateReplicaWithinLimit inserts a read replica only while its source holds fewer than maxReplicas of
// them. See storage.ReplicaAdmitter. The count and the insert run under the org's advisory lock that Create
// takes, and the source row is held FOR SHARE until commit, so neither two creates nor a create and the
// source's deletion can both win.
func (s *Store) CreateReplicaWithinLimit(replica *domain.DatabaseInstance, maxReplicas int) error {
	if err := domain.ValidateReplicaKind(replica); err != nil || !replica.IsReadReplica() {
		return storage.ErrReplicaSourceInvalid
	}
	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("begin replica create: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck // rollback after a commit is a no-op
	if _, err := tx.Exec(`SELECT pg_advisory_xact_lock($1, hashtext($2))`, orgProjectLimitLockSpace, replica.OrgID); err != nil {
		return fmt.Errorf("lock org project slots: %w", err)
	}
	if err := requireReplicaSource(tx, replica); err != nil {
		return err
	}
	var held int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM database_instances WHERE kind = 'READ_REPLICA' AND source_project_id = $1`,
		replica.SourceProjectID).Scan(&held); err != nil {
		return fmt.Errorf("count the source's replicas: %w", err)
	}
	if held >= maxReplicas {
		return storage.ErrReplicaLimitReached
	}
	if err := s.admitInsert(context.Background(), tx, replica, ""); err != nil {
		return err
	}
	return s.announceCreated(replica, tx.Commit())
}

var _ storage.ReplicaAdmitter = (*Store)(nil)
