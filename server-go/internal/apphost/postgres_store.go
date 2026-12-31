package apphost

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/excalibase/provisioning-poc/internal/planbudget"
	"github.com/lib/pq"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// appLimitLockSpace namespaces the per-project advisory lock the app limit
// is enforced under. Postgres keeps two-integer advisory locks in a key space
// of their own, separate from the single-bigint locks the schedulers lead on,
// so this cannot collide with them. It differs from the org project-limit
// space so the two limits never serialize against each other.
const appLimitLockSpace = 378

// uniqueViolation is the SQLSTATE a duplicate app name raises.
const uniqueViolation = "23505"

const errMarshalApp = "marshal app: %w"

// statusItIs is the detail of a refused status change.
const statusItIs = "it is %s"

// PostgresAppStore persists apps in the platform store (the `apps` table).
//
// The whole App is stored as a JSON document, the way the edge-function record
// is: the struct carries optional fields (env, health check path, resolved
// digest) and more will arrive with the deploy lifecycle, so a
// column-per-field schema would silently drop whatever was added last. The
// columns beside the document are extracted only for keys, ordering and the
// limit count.
type PostgresAppStore struct {
	db *sql.DB
	// budget admits the steps that grow an org's services (EXC-901); nil checks nothing.
	budget *planbudget.Gate
}

// SetPlanBudget wires the gate app creates, edits and status changes pass.
func (s *PostgresAppStore) SetPlanBudget(gate *planbudget.Gate) { s.budget = gate }

func NewPostgresAppStore(db *sql.DB) *PostgresAppStore {
	return &PostgresAppStore{db: db, budget: defaultBudget}
}

// Create inserts the app only while the project has a free app slot. See insert for how.
func (s *PostgresAppStore) Create(app *App, maxApps int) error {
	if app.PreviewOf != "" {
		return ErrPreviewAppPath
	}
	if err := CheckReservedEnv(nil, app.Env); err != nil {
		return err
	}
	return s.insert(app, maxApps)
}

// CreatePreview inserts the hidden app that runs a pull request's preview. It takes no slot of the
// project's app cap, but the plan budget admits it like any app, so a project with no room is refused.
func (s *PostgresAppStore) CreatePreview(app *App) error {
	if app.PreviewOf == "" {
		return ErrPreviewAppPath
	}
	return s.insert(app, 0)
}

// insert stores the app, and a person's app only while the project has a free app slot.
//
// Counting and inserting in one transaction is not enough on its own: at READ
// COMMITTED neither transaction sees the other's uncommitted row, so two
// concurrent creates would both count the same free slot and both commit. The
// transaction therefore takes an advisory lock keyed on the project first. The
// lock is held to commit (pg_advisory_xact_lock releases at end of
// transaction, on rollback too), so the second create blocks until the first
// row is committed and visible, then counts it. Locking on a value rather than
// a row means a project with no app yet is serialized just the same.
func (s *PostgresAppStore) insert(app *App, maxApps int) error {
	now := time.Now().UTC()
	app.LifecycleFailure = nil
	app.Suspension = nil
	app.StoppedByDeletion, app.LeftForOwner, app.StoppedBy = false, false, ""
	app.Version = 1
	app.CreatedAt = now
	app.UpdatedAt = now
	if err := app.Validate(); err != nil {
		return err
	}

	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("begin app create transaction: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck // rollback after a commit is a no-op

	if _, err := tx.Exec(`SELECT pg_advisory_xact_lock($1, hashtext($2))`,
		appLimitLockSpace, app.ProjectID); err != nil {
		return fmt.Errorf("lock project app slots: %w", err)
	}

	if app.PreviewOf == "" {
		if err := checkAppSlot(tx, app.ProjectID, maxApps); err != nil {
			return err
		}
	} else if err := lockLiveParent(tx, app); err != nil {
		return err
	}

	blob, err := json.Marshal(app)
	if err != nil {
		return fmt.Errorf(errMarshalApp, err)
	}
	if err := admitApp(context.Background(), s.budget, tx, app.ProjectID, func(context.Context) (planbudget.Size, error) {
		return planbudget.ReservedApp(blob)
	}); err != nil {
		return err
	}
	if err := refuseLeavingProject(tx, app.ProjectID); err != nil {
		return err
	}
	const q = `
INSERT INTO apps (project_id, id, name, status, version, doc, created_at, updated_at, preview_of, container_id)
VALUES ($1, $2, $3, $4, $5, $6, $7, $7, NULLIF($8, ''), COALESCE((SELECT container_id FROM database_instances WHERE project_id = $1), (SELECT id FROM projects WHERE id = $1)))`
	if _, err := tx.Exec(q, app.ProjectID, app.ID, app.Name, app.Status, app.Version, blob, now, app.PreviewOf); err != nil {
		return createError(err)
	}
	return tx.Commit()
}

// checkAppSlot refuses once the project holds as many apps a person made as its plan allows. Previews do not count.
func checkAppSlot(tx *sql.Tx, projectID string, maxApps int) error {
	var held int
	if err := tx.QueryRow(`SELECT count(*) FROM apps WHERE project_id = $1 AND preview_of IS NULL`, projectID).
		Scan(&held); err != nil {
		return fmt.Errorf("count project apps: %w", err)
	}
	if held < maxApps {
		return nil
	}
	holders, err := slotHolders(tx, projectID)
	if err != nil {
		return err
	}
	return AppLimitError{Limit: maxApps, Holders: holders}
}

// createError maps a duplicate key onto the reason the caller can act on: a
// name already used, or the same app id inserted twice.
func createError(err error) error {
	var pqErr *pq.Error
	if errors.As(err, &pqErr) && string(pqErr.Code) == uniqueViolation {
		if pqErr.Constraint == "apps_pkey" {
			return fmt.Errorf("app id already exists: %w", ErrAppNameTaken)
		}
		return ErrAppNameTaken
	}
	return fmt.Errorf("create app: %w", err)
}

// Get returns nil, nil when the project holds no such app.
func (s *PostgresAppStore) Get(projectID, id string) (*App, error) {
	if err := ValidateProjectID(projectID); err != nil {
		return nil, err
	}
	if err := ValidateID(id); err != nil {
		return nil, err
	}
	var blob []byte
	err := s.db.QueryRow(
		`SELECT doc FROM apps WHERE project_id = $1 AND id = $2`, projectID, id).Scan(&blob)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get app: %w", err)
	}
	return decodeApp(blob)
}

// List returns every app of the project, previews included, ordered by name so the response is stable.
// It is what the platform reads: a preview is a real workload, so quota, stop, limits and clean-up see it.
func (s *PostgresAppStore) List(projectID string) ([]*App, error) {
	if err := ValidateProjectID(projectID); err != nil {
		return nil, err
	}
	rows, err := s.db.Query(
		`SELECT doc FROM apps WHERE project_id = $1 ORDER BY name`, projectID)
	if err != nil {
		return nil, fmt.Errorf("list apps: %w", err)
	}
	defer rows.Close()

	out := make([]*App, 0)
	for rows.Next() {
		var blob []byte
		if err := rows.Scan(&blob); err != nil {
			return nil, fmt.Errorf("scan app: %w", err)
		}
		app, err := decodeApp(blob)
		if err != nil {
			return nil, err
		}
		out = append(out, app)
	}
	return out, rows.Err()
}

// ListOwn returns the apps a person made, ordered by name: no preview. It is what a person is shown and counted by.
func (s *PostgresAppStore) ListOwn(projectID string) ([]*App, error) {
	if err := ValidateProjectID(projectID); err != nil {
		return nil, err
	}
	rows, err := s.db.Query(
		`SELECT doc FROM apps WHERE project_id = $1 AND preview_of IS NULL ORDER BY name`, projectID)
	if err != nil {
		return nil, fmt.Errorf("list own apps: %w", err)
	}
	defer rows.Close()

	out := make([]*App, 0)
	for rows.Next() {
		var blob []byte
		if err := rows.Scan(&blob); err != nil {
			return nil, fmt.Errorf("scan app: %w", err)
		}
		app, err := decodeApp(blob)
		if err != nil {
			return nil, err
		}
		out = append(out, app)
	}
	return out, rows.Err()
}

// Update replaces the stored record, but only while the row still holds the
// version the caller read.
//
// The version is compared inside the transaction, under the row lock, so the
// comparison and the write cannot be separated: two developers who read the
// same app and both patch it do not silently lose one of the changes — the
// second is told the app moved. created_at is read back from the row for the
// same reason, so a stale copy cannot rewrite the app's history, and so is the
// status, which a deploy may have moved since the caller read the app.
func (s *PostgresAppStore) Update(app *App, expectedVersion int) error {
	if err := app.Validate(); err != nil {
		return err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("begin app update transaction: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck // rollback after a commit is a no-op

	if err := refuseNewReservedEnv(tx, app); err != nil {
		return err
	}
	if err := updateAppInTx(tx, s.budget, app, expectedVersion); err != nil {
		return err
	}
	return tx.Commit()
}

// refuseNewReservedEnv holds an edit to CheckReservedEnv against the row it replaces, under its lock. A
// deploy's own write is not an edit: it may put an older configuration back. A preview's variables are
// built from its app's and from the preview set, which have their own checks.
func refuseNewReservedEnv(tx *sql.Tx, app *App) error {
	if app.PreviewOf != "" {
		return nil
	}
	var blob []byte
	err := tx.QueryRow(`SELECT doc FROM apps WHERE project_id = $1 AND id = $2 FOR UPDATE`, app.ProjectID, app.ID).Scan(&blob)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrAppNotFound
	}
	if err != nil {
		return fmt.Errorf("read app variables for update: %w", err)
	}
	held, err := decodeApp(blob)
	if err != nil {
		return err
	}
	return CheckReservedEnv(held.Env, app.Env)
}

// keepOtherWriters puts back what only RecordLifecycleFailure and RecordSuspension write.
func keepOtherWriters(app *App, failure, suspension []byte) error {
	app.LifecycleFailure, app.Suspension = nil, nil
	if len(failure) > 0 {
		if err := json.Unmarshal(failure, &app.LifecycleFailure); err != nil {
			return fmt.Errorf("read app lifecycle failure: %w", err)
		}
	}
	if len(suspension) > 0 {
		if err := json.Unmarshal(suspension, &app.Suspension); err != nil {
			return fmt.Errorf("read app suspension: %w", err)
		}
	}
	return nil
}

// updateAppInTx writes the app at expectedVersion inside tx, keeping what only other writers set.
func updateAppInTx(tx *sql.Tx, budget *planbudget.Gate, app *App, expectedVersion int) error {
	var version int
	var createdAt time.Time
	var status string
	var failure, suspension, held []byte
	var stoppedByDeletion, leftForOwner bool
	var stoppedBy StoppedBy
	err := tx.QueryRow(
		`SELECT version, created_at, status, doc->'lifecycleFailure', doc->'suspension', doc, COALESCE((doc->>'stoppedByDeletion')::boolean, false), COALESCE((doc->>'leftForOwner')::boolean, false), COALESCE(doc->>'stoppedBy', '') FROM apps WHERE project_id = $1 AND id = $2 FOR UPDATE`,
		app.ProjectID, app.ID).Scan(&version, &createdAt, &status, &failure, &suspension, &held, &stoppedByDeletion, &leftForOwner, &stoppedBy)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrAppNotFound
	}
	if err != nil {
		return fmt.Errorf("read app for update: %w", err)
	}

	if status == StatusDeleting {
		return ErrAppBusy
	}
	if version != expectedVersion {
		return domain.Refuse(ErrAppVersionConflict, "it is at version %d, not %d", version, expectedVersion)
	}
	app.Version = version + 1
	app.CreatedAt = createdAt
	// Only a finished deploy moves the status; the caller's copy may predate it.
	app.Status = status
	app.StoppedByDeletion, app.LeftForOwner, app.StoppedBy = stoppedByDeletion, leftForOwner, stoppedBy
	if err := keepOtherWriters(app, failure, suspension); err != nil {
		return err
	}
	app.UpdatedAt = time.Now().UTC()
	blob, err := json.Marshal(app)
	if err != nil {
		return fmt.Errorf(errMarshalApp, err)
	}

	if err := admitApp(context.Background(), budget, tx, app.ProjectID, func(context.Context) (planbudget.Size, error) {
		return growth(held, blob, status)
	}); err != nil {
		return err
	}
	const q = `
UPDATE apps SET name = $3, status = $4, version = $5, doc = $6, updated_at = $7
WHERE project_id = $1 AND id = $2`
	if _, err := tx.Exec(q, app.ProjectID, app.ID, app.Name, app.Status, app.Version, blob, app.UpdatedAt); err != nil {
		var pqErr *pq.Error
		if errors.As(err, &pqErr) && string(pqErr.Code) == uniqueViolation {
			return ErrAppNameTaken
		}
		return fmt.Errorf("update app: %w", err)
	}
	return nil
}

// Transition locks the app row before the deploy rows, the same order Finish
// and the deploy store's Create take them in.
func (s *PostgresAppStore) Transition(projectID, id string, from []string, to string) (*App, error) {
	return s.transition(projectID, id, from, to, "")
}

func (s *PostgresAppStore) Stop(projectID, id string, from []string, by StoppedBy) (*App, error) {
	return s.transition(projectID, id, from, StatusPausing, by)
}

// supersedeUnfinished ends the app's deploys that are under way: a new status means they no longer speak for the app.
func supersedeUnfinished(tx *sql.Tx, projectID, id string) error {
	if _, err := tx.Exec(
		`UPDATE app_deploys SET status = $3 WHERE project_id = $1 AND app_id = $2 AND status IN ($4, $5)`,
		projectID, id, DeployStatusSuperseded, DeployStatusPending, DeployStatusRolling); err != nil {
		return fmt.Errorf("supersede unfinished deploys: %w", err)
	}
	return nil
}

// asked is the status a transition of an app in status writes. The owner's pause of a paused app writes only the name:
// a deploy of it may be rolling out, and goes on.
func asked(status, to string, from []string, by StoppedBy) (string, bool, error) {
	if by == StopByOwner && status == StatusStopped {
		return StatusStopped, true, nil
	}
	if !slices.Contains(from, status) {
		return "", false, domain.Refuse(ErrAppStatusConflict, statusItIs, status)
	}
	return to, false, nil
}

// stopName is who a stopped app belongs to after the status went to to; an app that is not stopped belongs to nobody.
func stopName(status, to string, had, by StoppedBy) StoppedBy {
	if to != StatusPausing && to != StatusStopped {
		return ""
	}
	begun := status == StatusPausing || status == StatusStopped
	if by == "" || begun && had != "" && by != StopByOwner {
		return had
	}
	return by
}

func (s *PostgresAppStore) transition(projectID, id string, from []string, to string, by StoppedBy) (*App, error) {
	if err := ValidateProjectID(projectID); err != nil {
		return nil, err
	}
	if err := ValidateID(id); err != nil {
		return nil, err
	}
	if !validStatuses[to] {
		return nil, fmt.Errorf("unknown app status: %q", to)
	}
	tx, err := s.db.Begin()
	if err != nil {
		return nil, fmt.Errorf("begin app transition: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck // rollback after a commit is a no-op

	var blob []byte
	var status string
	var had StoppedBy
	err = tx.QueryRow(`SELECT doc, status, COALESCE(doc->>'stoppedBy', '') FROM apps WHERE project_id = $1 AND id = $2 FOR UPDATE`,
		projectID, id).Scan(&blob, &status, &had)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrAppNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("read app for transition: %w", err)
	}
	to, nameOnly, err := asked(status, to, from, by)
	if err != nil {
		return nil, err
	}
	name := stopName(status, to, had, by)
	if err := admitApp(context.Background(), s.budget, tx, projectID, func(context.Context) (planbudget.Size, error) {
		return growth(blob, blob, to)
	}); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(
		`UPDATE apps SET status = $3, doc = doc || jsonb_build_object('status', $3::text, 'stoppedBy', $4::text), updated_at = now()
		 WHERE project_id = $1 AND id = $2`, projectID, id, to, string(name)); err != nil {
		return nil, fmt.Errorf("record app status: %w", err)
	}
	if !nameOnly {
		if err := supersedeUnfinished(tx, projectID, id); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit app transition: %w", err)
	}
	app, err := decodeApp(blob)
	if err != nil {
		return nil, err
	}
	app.Status, app.StoppedBy = to, name
	return app, nil
}

// Delete removes the row, and its deploy history with it, only after a
// teardown has claimed the app; a row in any other status still describes a
// workload that may be running.
func (s *PostgresAppStore) Delete(projectID, id string) error {
	if err := ValidateProjectID(projectID); err != nil {
		return err
	}
	if err := ValidateID(id); err != nil {
		return err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("begin app delete: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck // rollback after a commit is a no-op
	// The row lock orders this against a preview app being made for it: one of the two sees the other.
	if _, err := tx.Exec(`SELECT 1 FROM apps WHERE project_id = $1 AND id = $2 FOR UPDATE`, projectID, id); err != nil {
		return fmt.Errorf("lock app for delete: %w", err)
	}
	var previews int
	if err := tx.QueryRow(`SELECT count(*) FROM apps WHERE project_id = $1 AND preview_of = $2`, projectID, id).Scan(&previews); err != nil {
		return fmt.Errorf("count the app's previews: %w", err)
	}
	if previews > 0 {
		return ErrPreviewsRemain
	}
	var status string
	err = tx.QueryRow(
		`WITH target AS (SELECT status FROM apps WHERE project_id = $1 AND id = $2),
		      removed AS (DELETE FROM apps WHERE project_id = $1 AND id = $2 AND status = $3 RETURNING status)
		 SELECT COALESCE((SELECT status FROM removed), (SELECT status FROM target), '')`,
		projectID, id, StatusDeleting).Scan(&status)
	if err != nil {
		return fmt.Errorf("delete app: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit app delete: %w", err)
	}
	switch status {
	case "":
		return ErrAppNotFound
	case StatusDeleting:
		return nil
	default:
		return domain.Refuse(ErrAppStatusConflict, "it is %s, not being deleted", status)
	}
}

// RecordLifecycleFailure writes or clears the failure inside the stored record
// without touching its version: it is an outcome, not an edit.
func (s *PostgresAppStore) RecordLifecycleFailure(projectID, id string, failure *LifecycleFailure) error {
	if err := ValidateProjectID(projectID); err != nil {
		return err
	}
	if err := ValidateID(id); err != nil {
		return err
	}
	var res sql.Result
	var err error
	if failure == nil {
		res, err = s.db.Exec(`UPDATE apps SET doc = doc - 'lifecycleFailure' WHERE project_id = $1 AND id = $2`,
			projectID, id)
	} else {
		blob, merr := json.Marshal(failure)
		if merr != nil {
			return fmt.Errorf("marshal app lifecycle failure: %w", merr)
		}
		res, err = s.db.Exec(`UPDATE apps SET doc = jsonb_set(doc, '{lifecycleFailure}', $3::jsonb) WHERE project_id = $1 AND id = $2`,
			projectID, id, string(blob))
	}
	if err != nil {
		return fmt.Errorf("record app lifecycle failure: %w", err)
	}
	if n, err := res.RowsAffected(); err != nil {
		return fmt.Errorf("record app lifecycle failure: %w", err)
	} else if n == 0 {
		return ErrAppNotFound
	}
	return nil
}

// PurgeProjectApps removes every app of a project being deleted, with its
// deploy history, once the namespace its workloads ran in is gone.
func (s *PostgresAppStore) PurgeProjectApps(projectID string) (int, error) {
	if err := ValidateProjectID(projectID); err != nil {
		return 0, err
	}
	res, err := s.db.Exec(`DELETE FROM apps WHERE project_id = $1`, projectID)
	if err != nil {
		return 0, fmt.Errorf("purge project apps: %w", err)
	}
	removed, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("purge project apps: %w", err)
	}
	return int(removed), nil
}

func (s *PostgresAppStore) ListAutoDeploy() ([]*App, error) {
	rows, err := s.db.Query(`SELECT doc FROM apps WHERE doc @> '{"autoDeploy": true}' ORDER BY project_id, name`)
	if err != nil {
		return nil, fmt.Errorf("list auto-deploy apps: %w", err)
	}
	defer rows.Close()
	out := make([]*App, 0)
	for rows.Next() {
		var blob []byte
		if err := rows.Scan(&blob); err != nil {
			return nil, fmt.Errorf("scan app: %w", err)
		}
		app, err := decodeApp(blob)
		if err != nil {
			return nil, err
		}
		out = append(out, app)
	}
	return out, rows.Err()
}

func (s *PostgresAppStore) RecordImageWatch(projectID, id string, watch ImageWatch) error {
	if err := ValidateProjectID(projectID); err != nil {
		return err
	}
	if err := ValidateID(id); err != nil {
		return err
	}
	blob, err := json.Marshal(watch)
	if err != nil {
		return fmt.Errorf("marshal image watch: %w", err)
	}
	res, err := s.db.Exec(`UPDATE apps SET doc = jsonb_set(doc, '{imageWatch}', $3::jsonb) WHERE project_id = $1 AND id = $2`,
		projectID, id, string(blob))
	if err != nil {
		return fmt.Errorf("record image watch: %w", err)
	}
	if n, err := res.RowsAffected(); err != nil {
		return fmt.Errorf("record image watch: %w", err)
	} else if n == 0 {
		return ErrAppNotFound
	}
	return nil
}

func decodeApp(blob []byte) (*App, error) {
	var app App
	if err := json.Unmarshal(blob, &app); err != nil {
		return nil, fmt.Errorf("unmarshal app: %w", err)
	}
	return &app, nil
}

// slotHolders are the project's apps in the order they were created, for the limit's refusal to name.
func slotHolders(tx *sql.Tx, projectID string) ([]SlotHolder, error) {
	rows, err := tx.Query(`
SELECT a.name, EXISTS (SELECT 1 FROM app_deploys d WHERE d.app_id = a.id AND d.status = $2)
FROM apps a WHERE a.project_id = $1 AND a.preview_of IS NULL ORDER BY a.created_at, a.name`, projectID, DeployStatusSucceeded)
	if err != nil {
		return nil, fmt.Errorf("list the apps holding the project's slots: %w", err)
	}
	defer rows.Close()
	var holders []SlotHolder
	for rows.Next() {
		var holder SlotHolder
		if err := rows.Scan(&holder.Name, &holder.Deployed); err != nil {
			return nil, fmt.Errorf("read an app holding a slot: %w", err)
		}
		holders = append(holders, holder)
	}
	return holders, rows.Err()
}

// lockLiveParent takes a share lock on a preview app's parent and refuses one that is gone or being deleted, so
// a delete that has begun is never given a new preview app it would then have to remove.
func lockLiveParent(tx *sql.Tx, app *App) error {
	var status string
	err := tx.QueryRow(`SELECT status FROM apps WHERE project_id = $1 AND id = $2 FOR SHARE`, app.ProjectID, app.PreviewOf).Scan(&status)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && status == StatusDeleting) {
		return ErrPreviewParentGone
	}
	if err != nil {
		return fmt.Errorf("lock the preview's parent: %w", err)
	}
	return nil
}

// refuseLeavingProject reads the project's database row FOR SHARE, the last lock a create takes, so it waits for a
// delete claim (which holds the row FOR UPDATE) and sees the status the claim set. A project with no database row
// (a container id) has nothing to leave. One read of the primary key.
func refuseLeavingProject(tx *sql.Tx, projectID string) error {
	var status string
	err := tx.QueryRow(`SELECT status FROM database_instances WHERE project_id = $1 FOR SHARE`, projectID).Scan(&status)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read the project before filing an app: %w", err)
	}
	if status == string(domain.StatusPendingDeletion) || domain.IsDeletionStatus(status) {
		return ErrProjectLeaving
	}
	return nil
}
