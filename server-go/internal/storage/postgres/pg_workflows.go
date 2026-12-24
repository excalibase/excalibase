package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/excalibase/provisioning-poc/internal/workflow/model"
	"github.com/lib/pq"
)

// Every workflow query takes the project id as its first predicate, so another
// project's id answers model.ErrNotFound and writes nothing. Queries are single
// literals: the analyzer must see constant text.
const (
	insertWorkflowSQL         = `INSERT INTO workflows (id, project_id, slug, name, current_revision, enabled, created_by) VALUES ($1, $2, $3, $4, 1, $5, $6)`
	insertWorkflowRevisionSQL = `INSERT INTO workflow_revisions (project_id, workflow_id, revision, source_yaml, compiled, checksum, created_by) VALUES ($1, $2, $3, $4, $5::jsonb, $6, $7)`
	bumpWorkflowRevisionSQL   = `UPDATE workflows SET current_revision = current_revision + 1, name = $3, updated_at = NOW() WHERE project_id = $1 AND id = $2 AND deleted_at IS NULL RETURNING current_revision`
	getWorkflowSQL            = `SELECT id, project_id, slug, name, current_revision, enabled, created_by, created_at, updated_at FROM workflows WHERE project_id = $1 AND id = $2 AND deleted_at IS NULL`
	listWorkflowsSQL          = `SELECT id, project_id, slug, name, current_revision, enabled, created_by, created_at, updated_at FROM workflows WHERE project_id = $1 AND deleted_at IS NULL ORDER BY slug`
	enableWorkflowSQL         = `UPDATE workflows SET enabled = $3, updated_at = NOW() WHERE project_id = $1 AND id = $2 AND deleted_at IS NULL`
	deleteWorkflowSQL         = `UPDATE workflows SET deleted_at = NOW(), enabled = FALSE, updated_at = NOW() WHERE project_id = $1 AND id = $2 AND deleted_at IS NULL`
	getWorkflowRevisionSQL    = `SELECT r.project_id, r.workflow_id, r.revision, r.source_yaml, r.compiled, r.checksum, r.created_by, r.created_at FROM workflow_revisions r JOIN workflows w ON w.id = r.workflow_id WHERE r.project_id = $1 AND r.workflow_id = $2 AND r.revision = $3 AND w.deleted_at IS NULL`
	listWorkflowRevisionsSQL  = `SELECT r.project_id, r.workflow_id, r.revision, r.source_yaml, r.compiled, r.checksum, r.created_by, r.created_at FROM workflow_revisions r JOIN workflows w ON w.id = r.workflow_id WHERE r.project_id = $1 AND r.workflow_id = $2 AND w.deleted_at IS NULL ORDER BY r.revision DESC`
)

// CreateWorkflow stores a workflow with its first revision.
func (s *Store) CreateWorkflow(ctx context.Context, wf model.Workflow, rev model.Revision) error {
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, insertWorkflowSQL, wf.ID, wf.ProjectID, wf.Slug, wf.Name, wf.Enabled, wf.CreatedBy); err != nil {
			return err
		}
		rev.ProjectID, rev.WorkflowID, rev.Number = wf.ProjectID, wf.ID, 1
		return insertWorkflowRevision(ctx, tx, rev)
	})
	var pqErr *pq.Error
	switch {
	case isUniqueViolation(err):
		return model.ErrSlugTaken
	case errors.As(err, &pqErr) && pqErr.Code == foreignKeyViolation:
		return model.ErrNotFound
	case err != nil:
		return fmt.Errorf("create workflow: %w", err)
	}
	return nil
}

func insertWorkflowRevision(ctx context.Context, tx *sql.Tx, rev model.Revision) error {
	_, err := tx.ExecContext(ctx, insertWorkflowRevisionSQL, rev.ProjectID, rev.WorkflowID, rev.Number,
		rev.SourceYAML, jsonObject(rev.Compiled), rev.Checksum, rev.CreatedBy)
	return err
}

// jsonObject binds a JSON column that is never NULL.
func jsonObject(raw []byte) string {
	if len(raw) == 0 {
		return "{}"
	}
	return string(raw)
}

// AddRevision makes rev the workflow's current revision and returns its number.
func (s *Store) AddRevision(ctx context.Context, projectID, workflowID string, rev model.Revision, name string) (int, error) {
	var number int
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		if err := tx.QueryRowContext(ctx, bumpWorkflowRevisionSQL, projectID, workflowID, name).Scan(&number); err != nil {
			return err
		}
		rev.ProjectID, rev.WorkflowID, rev.Number = projectID, workflowID, number
		return insertWorkflowRevision(ctx, tx, rev)
	})
	if err != nil {
		return 0, workflowError("add workflow revision", err)
	}
	return number, nil
}

// workflowError names a missing row model.ErrNotFound.
func workflowError(doing string, err error) error {
	if errors.Is(err, sql.ErrNoRows) {
		return model.ErrNotFound
	}
	return fmt.Errorf(whatFailed, doing, err)
}

// queryAll reads every row of a query.
func queryAll[T any](ctx context.Context, db queryer, scan func(rowScanner) (T, error), query string, args ...any) ([]T, error) {
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	all := []T{}
	for rows.Next() {
		item, err := scan(rows)
		if err != nil {
			return nil, err
		}
		all = append(all, item)
	}
	return all, rows.Err()
}

type queryer interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

func scanWorkflow(row rowScanner) (model.Workflow, error) {
	var w model.Workflow
	err := row.Scan(&w.ID, &w.ProjectID, &w.Slug, &w.Name, &w.CurrentRevision, &w.Enabled, &w.CreatedBy, &w.CreatedAt, &w.UpdatedAt)
	return w, err
}

func scanWorkflowRevision(row rowScanner) (model.Revision, error) {
	var r model.Revision
	var compiled []byte
	err := row.Scan(&r.ProjectID, &r.WorkflowID, &r.Number, &r.SourceYAML, &compiled, &r.Checksum, &r.CreatedBy, &r.CreatedAt)
	r.Compiled = compiled
	return r, err
}

// GetWorkflow returns one live workflow of the project.
func (s *Store) GetWorkflow(ctx context.Context, projectID, workflowID string) (model.Workflow, error) {
	workflow, err := scanWorkflow(s.db.QueryRowContext(ctx, getWorkflowSQL, projectID, workflowID))
	if err != nil {
		return model.Workflow{}, workflowError("get workflow", err)
	}
	return workflow, nil
}

// ListWorkflows returns the project's live workflows by slug.
func (s *Store) ListWorkflows(ctx context.Context, projectID string) ([]model.Workflow, error) {
	workflows, err := queryAll(ctx, s.db, scanWorkflow, listWorkflowsSQL, projectID)
	if err != nil {
		return nil, fmt.Errorf("list workflows: %w", err)
	}
	return workflows, nil
}

// SetWorkflowEnabled switches a workflow's triggers on or off.
func (s *Store) SetWorkflowEnabled(ctx context.Context, projectID, workflowID string, enabled bool) error {
	return s.execOneWorkflow(ctx, "enable workflow", enableWorkflowSQL, projectID, workflowID, enabled)
}

// DeleteWorkflow marks the workflow deleted; its revisions and runs stay until the project goes.
func (s *Store) DeleteWorkflow(ctx context.Context, projectID, workflowID string) error {
	return s.execOneWorkflow(ctx, "delete workflow", deleteWorkflowSQL, projectID, workflowID)
}

func (s *Store) execOneWorkflow(ctx context.Context, doing, query string, args ...any) error {
	result, err := s.db.ExecContext(ctx, query, args...)
	if err != nil {
		return fmt.Errorf(whatFailed, doing, err)
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf(whatFailed, doing, err)
	}
	if changed == 0 {
		return model.ErrNotFound
	}
	return nil
}

// GetRevision returns one revision of a live workflow.
func (s *Store) GetRevision(ctx context.Context, projectID, workflowID string, number int) (model.Revision, error) {
	revision, err := scanWorkflowRevision(s.db.QueryRowContext(ctx, getWorkflowRevisionSQL, projectID, workflowID, number))
	if err != nil {
		return model.Revision{}, workflowError("get workflow revision", err)
	}
	return revision, nil
}

// ListRevisions returns a live workflow's revisions, newest first.
func (s *Store) ListRevisions(ctx context.Context, projectID, workflowID string) ([]model.Revision, error) {
	revisions, err := queryAll(ctx, s.db, scanWorkflowRevision, listWorkflowRevisionsSQL, projectID, workflowID)
	if err != nil {
		return nil, fmt.Errorf("list workflow revisions: %w", err)
	}
	if len(revisions) == 0 {
		return nil, model.ErrNotFound
	}
	return revisions, nil
}
