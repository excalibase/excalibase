package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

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

func decodeMigrationRecord(data []byte) (domain.MigrationRecord, error) {
	var record domain.MigrationRecord
	err := json.Unmarshal(data, &record)
	return record, err
}

// Get is one record of the project, or nil.
func (t *MigrationHistoryTable) Get(ctx context.Context, projectID, id string) (*domain.MigrationRecord, error) {
	var data []byte
	err := t.db.QueryRowContext(ctx, `SELECT record FROM migration_history_records WHERE project_id = $1 AND id = $2`, projectID, id).Scan(&data)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	record, err := decodeMigrationRecord(data)
	if err != nil {
		return nil, fmt.Errorf("decode migration record %s of %s: %w", id, projectID, err)
	}
	return &record, nil
}

// Settle writes the final record over a RUNNING row, in one statement that checks the status, so two settlers
// (the run's own replica and the reaper) cannot both win.
func (t *MigrationHistoryTable) Settle(ctx context.Context, record domain.MigrationRecord) (bool, error) {
	data, err := json.Marshal(record)
	if err != nil {
		return false, fmt.Errorf("marshal migration record %s: %w", record.ID, err)
	}
	res, err := t.db.ExecContext(ctx,
		`UPDATE migration_history_records SET record = $3 WHERE project_id = $1 AND id = $2 AND record->>'status' = 'RUNNING'`,
		record.ProjectID, record.ID, data)
	if err != nil {
		return false, err
	}
	rows, err := res.RowsAffected()
	return rows == 1, err
}

// SettleRead is Settle that also leaves alone a row whose transaction is not the one the caller read.
func (t *MigrationHistoryTable) SettleRead(ctx context.Context, record domain.MigrationRecord, readTransactionID string) (bool, error) {
	data, err := json.Marshal(record)
	if err != nil {
		return false, fmt.Errorf("marshal migration record %s: %w", record.ID, err)
	}
	res, err := t.db.ExecContext(ctx,
		`UPDATE migration_history_records SET record = $3 WHERE project_id = $1 AND id = $2 AND record->>'status' = 'RUNNING' AND coalesce(record->>'transactionId', '') = $4`,
		record.ProjectID, record.ID, data, readTransactionID)
	if err != nil {
		return false, err
	}
	rows, err := res.RowsAffected()
	return rows == 1, err
}

// Resolve writes over a record whose outcome is unknown, in one statement that checks it still is, so a later
// answer cannot replace an earlier one.
func (t *MigrationHistoryTable) Resolve(ctx context.Context, record domain.MigrationRecord) (bool, error) {
	data, err := json.Marshal(record)
	if err != nil {
		return false, fmt.Errorf("marshal migration record %s: %w", record.ID, err)
	}
	res, err := t.db.ExecContext(ctx,
		`UPDATE migration_history_records SET record = $3 WHERE project_id = $1 AND id = $2 AND record->>'outcomeUnknown' = 'true'`,
		record.ProjectID, record.ID, data)
	if err != nil {
		return false, err
	}
	rows, err := res.RowsAffected()
	return rows == 1, err
}

// SaveTransaction sets only the transaction of a RUNNING row, so it never undoes a settlement made in between.
func (t *MigrationHistoryTable) SaveTransaction(ctx context.Context, projectID, id, transactionID, database string) (bool, error) {
	res, err := t.db.ExecContext(ctx,
		`UPDATE migration_history_records SET record = record || jsonb_build_object('transactionId', $3::text, 'transactionDatabase', $4::text) WHERE project_id = $1 AND id = $2 AND record->>'status' = 'RUNNING'`,
		projectID, id, transactionID, database)
	if err != nil {
		return false, err
	}
	rows, err := res.RowsAffected()
	return rows == 1, err
}

// Heartbeat sets only heartbeatAt of a RUNNING row, so it never undoes a settlement made in between.
func (t *MigrationHistoryTable) Heartbeat(ctx context.Context, projectID, id string, at time.Time) (bool, error) {
	stamp, err := json.Marshal(domain.UTCTime{Time: at})
	if err != nil {
		return false, err
	}
	res, err := t.db.ExecContext(ctx,
		`UPDATE migration_history_records SET record = jsonb_set(record, '{heartbeatAt}', $3::jsonb) WHERE project_id = $1 AND id = $2 AND record->>'status' = 'RUNNING'`,
		projectID, id, stamp)
	if err != nil {
		return false, err
	}
	rows, err := res.RowsAffected()
	return rows == 1, err
}

// ListRunning is every RUNNING record on every project, for the reaper.
func (t *MigrationHistoryTable) ListRunning(ctx context.Context) ([]domain.MigrationRecord, error) {
	// Import runs share the table (EXC-1179) and have their own reaper.
	rows, err := t.db.QueryContext(ctx, `SELECT record FROM migration_history_records WHERE record->>'status' = 'RUNNING' AND NOT starts_with(project_id, $1) ORDER BY project_id, id`, importRunPrefix)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var running []domain.MigrationRecord
	for rows.Next() {
		var data []byte
		if err := rows.Scan(&data); err != nil {
			return nil, err
		}
		record, err := decodeMigrationRecord(data)
		if err != nil {
			return nil, fmt.Errorf("decode a running migration record: %w", err)
		}
		running = append(running, record)
	}
	return running, rows.Err()
}
