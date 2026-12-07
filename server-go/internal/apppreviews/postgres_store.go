package apppreviews

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// Each statement is one whole literal, its column list spelled out as scanPreview reads it; a test pins every list.
const (
	selectPreviewByNumberSQL = `SELECT id, app_id, project_id, number, hostname, status, commit_sha, COALESCE(deployed_sha, ''), COALESCE(failure_reason, ''), created_by, created_at, updated_at FROM app_previews
		WHERE project_id = $1 AND app_id = $2 AND number = $3`
	selectPreviewByIDSQL = `SELECT id, app_id, project_id, number, hostname, status, commit_sha, COALESCE(deployed_sha, ''), COALESCE(failure_reason, ''), created_by, created_at, updated_at FROM app_previews
		WHERE project_id = $1 AND app_id = $2 AND id = $3`
	selectAppPreviewsSQL     = `SELECT id, app_id, project_id, number, hostname, status, commit_sha, COALESCE(deployed_sha, ''), COALESCE(failure_reason, ''), created_by, created_at, updated_at FROM app_previews WHERE project_id = $1 AND app_id = $2 ORDER BY created_at`
	selectProjectPreviewsSQL = `SELECT id, app_id, project_id, number, hostname, status, commit_sha, COALESCE(deployed_sha, ''), COALESCE(failure_reason, ''), created_by, created_at, updated_at FROM app_previews WHERE project_id = $1 ORDER BY created_at`
	selectDuePreviewsSQL     = `SELECT id, app_id, project_id, number, hostname, status, commit_sha, COALESCE(deployed_sha, ''), COALESCE(failure_reason, ''), created_by, created_at, updated_at FROM app_previews
		WHERE (status = $3 AND updated_at < NOW() - make_interval(secs => $2)) OR (status <> $3 AND updated_at < NOW() - make_interval(secs => $1))
		ORDER BY updated_at LIMIT $4`
)

// lockSpace serialises preview creation across replicas, so the caps hold.
const lockSpace = 6601

// PostgresStore keeps previews in app_previews.
type PostgresStore struct{ db *sql.DB }

var _ Store = (*PostgresStore)(nil)

func NewPostgresStore(db *sql.DB) *PostgresStore { return &PostgresStore{db: db} }

// lockPreviews takes the lock every change of a preview's standing holds, so they never interleave.
func lockPreviews(ctx context.Context, tx *sql.Tx) error {
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock($1)`, lockSpace); err != nil {
		return fmt.Errorf("lock preview counts: %w", err)
	}
	return nil
}

type scanner interface{ Scan(dest ...any) error }

func scanPreview(row scanner) (*Preview, error) {
	preview := &Preview{}
	err := row.Scan(&preview.ID, &preview.AppID, &preview.ProjectID, &preview.Number, &preview.Hostname, &preview.Status, &preview.CommitSHA,
		&preview.DeployedSHA, &preview.FailureReason, &preview.CreatedBy, &preview.CreatedAt, &preview.UpdatedAt)
	return preview, err
}

func (s *PostgresStore) Open(ctx context.Context, preview *Preview, maxPerProject, maxInstall int) (*Preview, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin preview open: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := lockPreviews(ctx, tx); err != nil {
		return nil, err
	}
	held, err := scanPreview(tx.QueryRowContext(ctx, selectPreviewByNumberSQL, preview.ProjectID, preview.AppID, preview.Number))
	switch {
	case err == nil:
		return reopen(ctx, tx, held, preview)
	case !errors.Is(err, sql.ErrNoRows):
		return nil, fmt.Errorf("read the preview: %w", err)
	}
	var inProject, inInstall int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FILTER (WHERE project_id = $1), count(*) FROM app_previews`,
		preview.ProjectID).Scan(&inProject, &inInstall); err != nil {
		return nil, fmt.Errorf("count previews: %w", err)
	}
	if inProject >= maxPerProject {
		return nil, ErrLimitReached
	}
	if inInstall >= maxInstall {
		return nil, ErrInstallFull
	}
	// The app's container as every other reader resolves it: its own, else the project it sits in when that is one.
	var container sql.NullString
	err = tx.QueryRowContext(ctx, `SELECT COALESCE(a.container_id, pc.id) FROM apps a LEFT JOIN projects pc ON pc.id = a.project_id
		WHERE a.id = $1 AND a.project_id = $2 AND a.status <> 'DELETING' FOR SHARE OF a`,
		preview.AppID, preview.ProjectID).Scan(&container)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil, ErrNotFound
	case err != nil:
		return nil, fmt.Errorf("read the app's container: %w", err)
	case container.String == "":
		return nil, ErrNoContainer
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO app_previews (id, app_id, project_id, container_id, number, hostname, status, commit_sha, created_by, created_at, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)`,
		preview.ID, preview.AppID, preview.ProjectID, container.String, preview.Number, preview.Hostname, preview.Status, preview.CommitSHA,
		preview.CreatedBy, preview.CreatedAt, preview.UpdatedAt); err != nil {
		return nil, fmt.Errorf("create the preview: %w", err)
	}
	created := *preview
	return &created, tx.Commit()
}

// reopen marks a held preview BUILDING at the new commit; one being removed is refused. The write also names the
// status it must not find, so a removal that lands after the row was read is refused, not overwritten.
func reopen(ctx context.Context, tx *sql.Tx, held, asked *Preview) (*Preview, error) {
	if held.Status == StatusRemoving {
		return nil, ErrRemoving
	}
	result, err := tx.ExecContext(ctx, `UPDATE app_previews SET status = $2, commit_sha = $3, failure_reason = NULL, updated_at = $4
		WHERE id = $1 AND status <> $5`, held.ID, StatusBuilding, asked.CommitSHA, asked.UpdatedAt, StatusRemoving)
	if err != nil {
		return nil, fmt.Errorf("reopen the preview: %w", err)
	}
	if err := touchedOne(result, ErrRemoving); err != nil {
		return nil, err
	}
	held.Status, held.CommitSHA, held.FailureReason, held.UpdatedAt = StatusBuilding, asked.CommitSHA, "", asked.UpdatedAt
	return held, tx.Commit()
}

func (s *PostgresStore) Get(ctx context.Context, projectID, appID, id string) (*Preview, error) {
	preview, err := scanPreview(s.db.QueryRowContext(ctx, selectPreviewByIDSQL, projectID, appID, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return preview, err
}

func (s *PostgresStore) List(ctx context.Context, projectID, appID string) ([]*Preview, error) {
	return s.query(ctx, "list previews", selectAppPreviewsSQL, projectID, appID)
}

func (s *PostgresStore) Count(ctx context.Context, projectID string) (int, error) {
	var count int
	err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM app_previews WHERE project_id = $1`, projectID).Scan(&count)
	return count, err
}

func (s *PostgresStore) FindByNumber(ctx context.Context, projectID, appID string, number int) (*Preview, error) {
	preview, err := scanPreview(s.db.QueryRowContext(ctx, selectPreviewByNumberSQL, projectID, appID, number))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return preview, err
}

// MarkReady is the conditional update that settles a wait: only a preview still BUILDING the commit that deployed, and only
// for the newest build of it, becomes ready, so of two replicas finishing the same wait one wins and the other gets ErrNotBuilding.
func (s *PostgresStore) MarkReady(ctx context.Context, projectID, id, deployedSHA, buildID string) error {
	result, err := s.db.ExecContext(ctx, `UPDATE app_previews SET status = $3, deployed_sha = $4, failure_reason = NULL, updated_at = NOW()
		WHERE project_id = $1 AND id = $2 AND status = $5 AND commit_sha = $4
		AND NOT EXISTS (SELECT 1 FROM site_builds n, site_builds me WHERE me.id = $6 AND n.app_preview_id = $2 AND n.created_at > me.created_at)`,
		projectID, id, StatusReady, deployedSHA, StatusBuilding, buildID)
	if err != nil {
		return fmt.Errorf("record the preview as ready: %w", err)
	}
	return s.settledNone(ctx, result, projectID, id)
}

// settledNone says why an update that settles a build touched no row: the preview is gone or being removed (ErrNotFound),
// or it is no longer building that commit (ErrNotBuilding).
func (s *PostgresStore) settledNone(ctx context.Context, result sql.Result, projectID, id string) error {
	if err := touchedOne(result, ErrNotBuilding); err == nil {
		return nil
	}
	var status string
	err := s.db.QueryRowContext(ctx, `SELECT status FROM app_previews WHERE project_id = $1 AND id = $2`, projectID, id).Scan(&status)
	if errors.Is(err, sql.ErrNoRows) || status == StatusRemoving {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	return ErrNotBuilding
}

func (s *PostgresStore) Fail(ctx context.Context, projectID, id, reason string) error {
	result, err := s.db.ExecContext(ctx, `UPDATE app_previews SET status = $3, failure_reason = $4, updated_at = NOW()
		WHERE project_id = $1 AND id = $2 AND status <> $5`, projectID, id, StatusFailed, reason, StatusRemoving)
	if err != nil {
		return fmt.Errorf("record why the preview failed: %w", err)
	}
	return touchedOne(result, ErrNotFound)
}

// MarkRemoving takes the same lock as Open, so a removal and a reopening of one pull request never interleave.
func (s *PostgresStore) MarkRemoving(ctx context.Context, projectID, id string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin the removal: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := lockPreviews(ctx, tx); err != nil {
		return err
	}
	result, err := tx.ExecContext(ctx, `UPDATE app_previews SET status = $3, updated_at = NOW() WHERE project_id = $1 AND id = $2`,
		projectID, id, StatusRemoving)
	if err != nil {
		return fmt.Errorf("mark the preview removing: %w", err)
	}
	if err := touchedOne(result, ErrNotFound); err != nil {
		return err
	}
	return tx.Commit()
}

// ClaimRemoval checks and takes the removal in one locked transaction, so two requests cannot both pass the check.
func (s *PostgresStore) ClaimRemoval(ctx context.Context, projectID, id string, grace time.Duration) (*RemovalClaim, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin the removal: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := lockPreviews(ctx, tx); err != nil {
		return nil, err
	}
	claim := &RemovalClaim{}
	var insideGrace bool
	err = tx.QueryRowContext(ctx, `SELECT status, updated_at, updated_at > NOW() - make_interval(secs => $3) FROM app_previews
		WHERE project_id = $1 AND id = $2`, projectID, id, grace.Seconds()).Scan(&claim.PreviousStatus, &claim.PreviousUpdatedAt, &insideGrace)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("read the preview to remove: %w", err)
	}
	if claim.PreviousStatus == StatusRemoving && insideGrace {
		return nil, ErrRemoving
	}
	if err := tx.QueryRowContext(ctx, `UPDATE app_previews SET status = $3, updated_at = NOW() WHERE project_id = $1 AND id = $2
		RETURNING updated_at`, projectID, id, StatusRemoving).Scan(&claim.ClaimedAt); err != nil {
		return nil, fmt.Errorf("mark the preview removing: %w", err)
	}
	return claim, tx.Commit()
}

// ReleaseRemoval restores the status a claim replaced, only while the row still carries the claim's own mark.
func (s *PostgresStore) ReleaseRemoval(ctx context.Context, projectID, id string, claim *RemovalClaim) error {
	_, err := s.db.ExecContext(ctx, `UPDATE app_previews SET status = $3, updated_at = $4
		WHERE project_id = $1 AND id = $2 AND status = $5 AND updated_at = $6`,
		projectID, id, claim.PreviousStatus, claim.PreviousUpdatedAt, StatusRemoving, claim.ClaimedAt)
	if err != nil {
		return fmt.Errorf("give the removal back: %w", err)
	}
	return nil
}

// ExpireRemoval backdates a claimed removal past the grace, only while the row still carries the claim's mark.
func (s *PostgresStore) ExpireRemoval(ctx context.Context, projectID, id string, claim *RemovalClaim, grace time.Duration) error {
	_, err := s.db.ExecContext(ctx, `UPDATE app_previews SET updated_at = NOW() - make_interval(secs => $3)
		WHERE project_id = $1 AND id = $2 AND status = $4 AND updated_at = $5`,
		projectID, id, (grace + time.Second).Seconds(), StatusRemoving, claim.ClaimedAt)
	if err != nil {
		return fmt.Errorf("leave the removal due: %w", err)
	}
	return nil
}

// Delete removes the preview and its builds. The row goes first: a build being queued holds it, so the delete waits
// for that build to commit and the builds are deleted after it, none left naming a preview that is gone.
func (s *PostgresStore) Delete(ctx context.Context, projectID, id string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin preview delete: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	result, err := tx.ExecContext(ctx, `DELETE FROM app_previews WHERE project_id = $1 AND id = $2`, projectID, id)
	if err != nil {
		return fmt.Errorf("delete the preview: %w", err)
	}
	if err := touchedOne(result, ErrNotFound); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM site_builds WHERE kind = 'app' AND app_preview_id = $1`, id); err != nil {
		return fmt.Errorf("delete the preview's builds: %w", err)
	}
	return tx.Commit()
}

// Projects answers the projects that hold at least one preview.
func (s *PostgresStore) Projects(ctx context.Context) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT DISTINCT project_id FROM app_previews ORDER BY project_id`)
	if err != nil {
		return nil, fmt.Errorf("list the projects holding previews: %w", err)
	}
	defer rows.Close()
	var projects []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		projects = append(projects, id)
	}
	return projects, rows.Err()
}

// ListProject answers every preview of the project, oldest first.
func (s *PostgresStore) ListProject(ctx context.Context, projectID string) ([]*Preview, error) {
	return s.query(ctx, "list the project's previews", selectProjectPreviewsSQL, projectID)
}

// Due answers the previews to sweep, oldest first: those not pushed to for idleFor, and removals that stopped part way
// (a removal started within stuckFor is still its caller's). Updated_at is the last push or the last step of a removal;
// every comparison is on the database clock, which stamps it.
func (s *PostgresStore) Due(ctx context.Context, idleFor, stuckFor time.Duration, limit int) ([]*Preview, error) {
	return s.query(ctx, "list the previews due removal", selectDuePreviewsSQL, idleFor.Seconds(), stuckFor.Seconds(), StatusRemoving, limit)
}

// Claim marks a due preview REMOVING and stamps it, under the lock Open and MarkRemoving take, so a push and a claim
// never interleave and of several sweepers one wins. The write repeats what makes the preview due.
func (s *PostgresStore) Claim(ctx context.Context, projectID, id string, idleFor, stuckFor time.Duration) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin the claim: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := lockPreviews(ctx, tx); err != nil {
		return err
	}
	result, err := tx.ExecContext(ctx, `UPDATE app_previews SET status = $3, updated_at = NOW() WHERE project_id = $1 AND id = $2
		AND ((status = $3 AND updated_at < NOW() - make_interval(secs => $5)) OR (status <> $3 AND updated_at < NOW() - make_interval(secs => $4)))`,
		projectID, id, StatusRemoving, idleFor.Seconds(), stuckFor.Seconds())
	if err != nil {
		return fmt.Errorf("claim the preview: %w", err)
	}
	if err := touchedOne(result, ErrNotFound); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *PostgresStore) query(ctx context.Context, doing, statement string, args ...any) ([]*Preview, error) {
	rows, err := s.db.QueryContext(ctx, statement, args...)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", doing, err)
	}
	defer rows.Close()
	var found []*Preview
	for rows.Next() {
		preview, err := scanPreview(rows)
		if err != nil {
			return nil, err
		}
		found = append(found, preview)
	}
	return found, rows.Err()
}

func touchedOne(result sql.Result, none error) error {
	changed, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if changed == 0 {
		return none
	}
	return nil
}

// FailBuilding fails a preview that is still BUILDING sha, for the newest build of it, and no other.
func (s *PostgresStore) FailBuilding(ctx context.Context, projectID, id, sha, buildID, reason string) error {
	result, err := s.db.ExecContext(ctx, `UPDATE app_previews SET status = $3, failure_reason = $4, updated_at = NOW()
		WHERE project_id = $1 AND id = $2 AND status = $5 AND commit_sha = $6
		AND NOT EXISTS (SELECT 1 FROM site_builds n, site_builds me WHERE me.id = $7 AND n.app_preview_id = $2 AND n.created_at > me.created_at)`,
		projectID, id, StatusFailed, reason, StatusBuilding, sha, buildID)
	if err != nil {
		return fmt.Errorf("record why the preview failed: %w", err)
	}
	return s.settledNone(ctx, result, projectID, id)
}
