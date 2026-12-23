package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/importrun"
)

// ImportRunTable keeps table import runs (EXC-1179) in the job table migrations use, migration_history_records,
// under a key of their own that no project id can be: migration reads, which go by project id, never see them.
type ImportRunTable struct{ db *sql.DB }

func NewImportRunTable(s *Store) *ImportRunTable { return &ImportRunTable{db: s.db} }

const importRunPrefix = "table-import/"

func importRunKey(projectID string) string { return importRunPrefix + projectID }

func (t *ImportRunTable) Insert(ctx context.Context, run importrun.Run) error {
	data, err := json.Marshal(run)
	if err != nil {
		return fmt.Errorf("marshal import run %s: %w", run.ID, err)
	}
	_, err = t.db.ExecContext(ctx, insertMigrationRecord, importRunKey(run.ProjectID), run.ID, data)
	return err
}

func (t *ImportRunTable) Get(ctx context.Context, projectID, id string) (*importrun.Run, error) {
	var data []byte
	err := t.db.QueryRowContext(ctx, `SELECT record FROM migration_history_records WHERE project_id = $1 AND id = $2`,
		importRunKey(projectID), id).Scan(&data)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var run importrun.Run
	if err := json.Unmarshal(data, &run); err != nil {
		return nil, fmt.Errorf("decode import run %s: %w", id, err)
	}
	return &run, nil
}

// Recent is newest first: an id starts with the time the run started.
func (t *ImportRunTable) Recent(ctx context.Context, projectID string, limit int) ([]importrun.Run, error) {
	return t.list(ctx, `SELECT record FROM migration_history_records WHERE project_id = $1 ORDER BY id DESC LIMIT $2`,
		importRunKey(projectID), limit)
}

// Running is every RUNNING import of every project, for the reaper.
func (t *ImportRunTable) Running(ctx context.Context) ([]importrun.Run, error) {
	return t.list(ctx, `SELECT record FROM migration_history_records WHERE starts_with(project_id, $1) AND record->>'status' = 'RUNNING' ORDER BY id`,
		importRunPrefix)
}

func (t *ImportRunTable) list(ctx context.Context, query string, args ...any) ([]importrun.Run, error) {
	rows, err := t.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	runs := []importrun.Run{}
	for rows.Next() {
		var data []byte
		if err := rows.Scan(&data); err != nil {
			return nil, err
		}
		var run importrun.Run
		if err := json.Unmarshal(data, &run); err != nil {
			return nil, fmt.Errorf("decode an import run: %w", err)
		}
		run.ProjectID = strings.TrimPrefix(run.ProjectID, importRunPrefix)
		runs = append(runs, run)
	}
	return runs, rows.Err()
}

func (t *ImportRunTable) SetTx(ctx context.Context, projectID, id, txID string) (bool, error) {
	return t.changed(ctx, `UPDATE migration_history_records SET record = jsonb_set(record, '{txId}', to_jsonb($3::text)) WHERE project_id = $1 AND id = $2 AND record->>'status' = 'RUNNING'`,
		importRunKey(projectID), id, txID)
}

func (t *ImportRunTable) MarkAccepted(ctx context.Context, projectID, id string) (bool, error) {
	return t.changed(ctx, `UPDATE migration_history_records SET record = jsonb_set(record, '{accepted}', 'true'::jsonb) WHERE project_id = $1 AND id = $2 AND record->>'status' = 'RUNNING'`,
		importRunKey(projectID), id)
}

func (t *ImportRunTable) MarkChecking(ctx context.Context, projectID, id string) (bool, error) {
	return t.changed(ctx, `UPDATE migration_history_records SET record = record || '{"accepted": true, "checking": true}'::jsonb WHERE project_id = $1 AND id = $2 AND record->>'status' = 'RUNNING'`,
		importRunKey(projectID), id)
}

// Unsettled looks the table up directly: the run that holds it may be older than any list of recent ones.
func (t *ImportRunTable) Unsettled(ctx context.Context, projectID, schema, table string) (bool, error) {
	var found bool
	err := t.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM migration_history_records WHERE project_id = $1 AND record->>'status' = 'RUNNING' AND record->>'schema' = $2 AND record->>'table' = $3)`,
		importRunKey(projectID), schema, table).Scan(&found)
	return found, err
}

func (t *ImportRunTable) Heartbeat(ctx context.Context, projectID, id string, at time.Time) (bool, error) {
	stamp, err := json.Marshal(domain.UTCTime{Time: at})
	if err != nil {
		return false, err
	}
	return t.changed(ctx, `UPDATE migration_history_records SET record = jsonb_set(record, '{heartbeatAt}', $3::jsonb) WHERE project_id = $1 AND id = $2 AND record->>'status' = 'RUNNING'`,
		importRunKey(projectID), id, stamp)
}

// Settle checks the status and the transaction in one statement, so a settler that read the run before its load
// took a transaction cannot say that nothing was written.
func (t *ImportRunTable) Settle(ctx context.Context, run importrun.Run) (bool, error) {
	data, err := json.Marshal(run)
	if err != nil {
		return false, fmt.Errorf("marshal import run %s: %w", run.ID, err)
	}
	return t.changed(ctx, `UPDATE migration_history_records SET record = $3 WHERE project_id = $1 AND id = $2 AND record->>'status' = 'RUNNING' AND COALESCE(record->>'txId', '') = $4`,
		importRunKey(run.ProjectID), run.ID, data, run.TxID)
}

func (t *ImportRunTable) changed(ctx context.Context, query string, args ...any) (bool, error) {
	res, err := t.db.ExecContext(ctx, query, args...)
	if err != nil {
		return false, err
	}
	rows, err := res.RowsAffected()
	return rows == 1, err
}

// deleteUnlistedRows removes what goes with a database and is not in projectOwnedTables: its import records, which
// a key of their own holds apart from the migrations, and the members of a container's last database.
func deleteUnlistedRows(tx *sql.Tx, projectID string) error {
	if _, err := tx.Exec(`DELETE FROM migration_history_records WHERE project_id = 'table-import/' || $1`, projectID); err != nil {
		return fmt.Errorf("delete import records: %w", err)
	}
	return deleteMembersOfLastDatabase(tx, projectID)
}
