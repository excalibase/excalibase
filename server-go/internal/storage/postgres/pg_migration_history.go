package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// MigrationHistoryTable keeps tenant migration records in migration_history_records,
// so every replica of the control plane reads and writes one history.
type MigrationHistoryTable struct{ db *sql.DB }

func NewMigrationHistoryTable(s *Store) *MigrationHistoryTable {
	return &MigrationHistoryTable{db: s.db}
}

const insertMigrationRecord = `INSERT INTO migration_history_records (project_id, id, record)
	VALUES ($1, $2, $3) ON CONFLICT (project_id, id) DO NOTHING`

func (t *MigrationHistoryTable) Insert(ctx context.Context, record domain.MigrationRecord) (bool, error) {
	data, err := json.Marshal(record)
	if err != nil {
		return false, fmt.Errorf("marshal migration record %s: %w", record.ID, err)
	}
	res, err := t.db.ExecContext(ctx, insertMigrationRecord, record.ProjectID, record.ID, data)
	if err != nil {
		return false, err
	}
	rows, err := res.RowsAffected()
	return rows == 1, err
}

func (t *MigrationHistoryTable) List(ctx context.Context, projectID string) ([]domain.MigrationRecord, error) {
	rows, err := t.db.QueryContext(ctx,
		`SELECT record FROM migration_history_records WHERE project_id = $1 ORDER BY id`, projectID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	records := []domain.MigrationRecord{}
	for rows.Next() {
		var data []byte
		if err := rows.Scan(&data); err != nil {
			return nil, err
		}
		var record domain.MigrationRecord
		if err := json.Unmarshal(data, &record); err != nil {
			return nil, fmt.Errorf("decode migration record of %s: %w", projectID, err)
		}
		records = append(records, record)
	}
	return records, rows.Err()
}

func (t *MigrationHistoryTable) ImportAll(ctx context.Context, records []domain.MigrationRecord) (int, error) {
	tx, err := t.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()
	added, err := insertRecords(ctx, tx, records)
	if err != nil {
		return 0, err
	}
	return added, tx.Commit()
}

func (t *MigrationHistoryTable) ReplaceAll(ctx context.Context, projectID string, records []domain.MigrationRecord) error {
	tx, err := t.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `DELETE FROM migration_history_records WHERE project_id = $1`, projectID); err != nil {
		return err
	}
	owned := make([]domain.MigrationRecord, len(records))
	for i, record := range records {
		record.ProjectID = projectID
		owned[i] = record
	}
	if _, err := insertRecords(ctx, tx, owned); err != nil {
		return err
	}
	return tx.Commit()
}

func insertRecords(ctx context.Context, tx *sql.Tx, records []domain.MigrationRecord) (int, error) {
	added := 0
	for _, record := range records {
		data, err := json.Marshal(record)
		if err != nil {
			return 0, fmt.Errorf("marshal migration record %s: %w", record.ID, err)
		}
		res, err := tx.ExecContext(ctx, insertMigrationRecord, record.ProjectID, record.ID, data)
		if err != nil {
			return 0, err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return 0, err
		}
		added += int(n)
	}
	return added, nil
}
