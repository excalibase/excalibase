package postgres

import (
	"fmt"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

const (
	findMarkedPromotionsSQL = `SELECT
	project_id, project_name, org_id, owner_id, database_type, tier, namespace,
	deployment_mode,
	host, read_only_host, port, database_name, username,
	deletion_protection, pooler_enabled, pooler_host, ssl_mode,
	webhook_url, postgres_version, documentdb, tags,
	status, current_stage, current_step, failure_reason, failure_stage, failure_step, rollback_log,
	deletion_step, deletion_error, deletion_held_by, deletion_delete_backups,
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
	FROM database_instances WHERE current_stage = 'PROMOTING'`
)

var _ storage.PromotionMarkLister = (*Store)(nil)

// FindMarkedPromotions lists the rows marked as being promoted. See storage.PromotionMarkLister.
func (s *Store) FindMarkedPromotions() ([]*domain.DatabaseInstance, error) {
	rows, err := s.db.Query(findMarkedPromotionsSQL)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	marked := make([]*domain.DatabaseInstance, 0)
	for rows.Next() {
		inst, err := scanInstanceFrom(rows)
		if err != nil {
			return nil, err
		}
		marked = append(marked, inst)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf(errIterateRows, err)
	}
	rows.Close()
	return storage.ServableInstances(marked, &s.infraNames), nil
}
