package apphost

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/planbudget"
)

// deployLockSpace is distinct from appLimitLockSpace (378) so a deploy and
// the project's app-slot count never wait on each other.
const deployLockSpace = 386

type PostgresDeployStore struct {
	db *sql.DB
	// claimDB carries watch claims; nil means db.
	claimDB *sql.DB
	// budget admits the steps that grow an org's services (EXC-901); nil checks nothing.
	budget *planbudget.Gate
}

// SetPlanBudget wires the gate a deploy and a plan-driven resize pass.
func (s *PostgresDeployStore) SetPlanBudget(gate *planbudget.Gate) { s.budget = gate }

func NewPostgresDeployStore(db *sql.DB) *PostgresDeployStore {
	return &PostgresDeployStore{db: db, budget: defaultBudget}
}

func (s *PostgresDeployStore) Create(deploy *Deploy) error {
	if deploy.Status != DeployStatusPending {
		return fmt.Errorf("a new deploy must be created %s, not %q", DeployStatusPending, deploy.Status)
	}
	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("begin deploy create transaction: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck // rollback after a commit is a no-op

	if _, err := tx.Exec(`SELECT pg_advisory_xact_lock($1, hashtext($2))`,
		deployLockSpace, deploy.AppID); err != nil {
		return fmt.Errorf("lock app deploy slot: %w", err)
	}
	if err := lockAppForDeploy(tx, deploy.ProjectID, deploy.AppID); err != nil {
		return err
	}
	if err := s.admitDeploy(tx, deploy.ProjectID, deploy.AppID); err != nil {
		return err
	}

	if _, err := tx.Exec(
		`UPDATE app_deploys SET status = $3 WHERE app_id = $1 AND status IN ($2, $4)`,
		deploy.AppID, DeployStatusPending, DeployStatusSuperseded, DeployStatusRolling); err != nil {
		return fmt.Errorf("supersede earlier deploy: %w", err)
	}
	// A canary the new deploy replaces never served everything: it ends aborted, and the deploy removes its copies.
	if _, err := tx.Exec(`UPDATE app_deploys SET status = $3, finished_at = now() WHERE app_id = $1 AND status = $2`,
		deploy.AppID, DeployStatusCanary, DeployStatusAborted); err != nil {
		return fmt.Errorf("abort the running canary: %w", err)
	}

	var maxRevision sql.NullInt64
	if err := tx.QueryRow(`SELECT max(revision) FROM app_deploys WHERE app_id = $1`, deploy.AppID).
		Scan(&maxRevision); err != nil {
		return fmt.Errorf("count app deploys: %w", err)
	}
	deploy.Revision = int(maxRevision.Int64) + 1

	spec, err := json.Marshal(deploy.Spec)
	if err != nil {
		return fmt.Errorf("marshal deploy spec: %w", err)
	}
	config, err := json.Marshal(deploy.Config)
	if err != nil {
		return fmt.Errorf("marshal deploy config: %w", err)
	}
	const q = `
INSERT INTO app_deploys (id, app_id, project_id, revision, image, spec, config, redeploy_of, status, created_by, created_at,
                         source, commit_sha, image_ref, digest, container_id)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15,
        (SELECT container_id FROM apps WHERE project_id = $3 AND id = $2))`
	if _, err := tx.Exec(q, deploy.ID, deploy.AppID, deploy.ProjectID, deploy.Revision,
		deploy.Image, spec, config, nullIfEmpty(deploy.RedeployOf), deploy.Status, deploy.CreatedBy, deploy.CreatedAt,
		nullIfEmpty(deploy.Source), nullIfEmpty(deploy.CommitSHA), nullIfEmpty(deploy.ImageRef), nullIfEmpty(deploy.Digest)); err != nil {
		return fmt.Errorf("create deploy: %w", err)
	}
	return tx.Commit()
}

func (s *PostgresDeployStore) RecordResize(resize *Deploy) error {
	if resize.Kind != DeployKindResize || resize.Status != DeployStatusSucceeded || resize.FinishedAt == nil {
		return fmt.Errorf("a resize is recorded as a finished %s entry", DeployKindResize)
	}
	spec, err := json.Marshal(resize.Spec)
	if err != nil {
		return fmt.Errorf("marshal resize spec: %w", err)
	}
	config, err := json.Marshal(resize.Config)
	if err != nil {
		return fmt.Errorf("marshal resize config: %w", err)
	}
	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("begin resize transaction: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck // rollback after a commit is a no-op

	if _, err := tx.Exec(`SELECT pg_advisory_xact_lock($1, hashtext($2))`, deployLockSpace, resize.AppID); err != nil {
		return fmt.Errorf("lock app deploy slot: %w", err)
	}
	if err := lockResumingApp(tx, resize.ProjectID, resize.AppID); err != nil {
		return err
	}
	if err := tx.QueryRow(`SELECT COALESCE(max(revision), 0) + 1 FROM app_deploys WHERE app_id = $1`, resize.AppID).
		Scan(&resize.Revision); err != nil {
		return fmt.Errorf("count app deploys: %w", err)
	}
	const q = `
INSERT INTO app_deploys (id, app_id, project_id, revision, image, spec, config, status, created_by, created_at, finished_at, kind, container_id)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12,
        (SELECT container_id FROM apps WHERE project_id = $3 AND id = $2))`
	if _, err := tx.Exec(q, resize.ID, resize.AppID, resize.ProjectID, resize.Revision, resize.Image, spec, config,
		resize.Status, resize.CreatedBy, resize.CreatedAt, resize.FinishedAt, resize.Kind); err != nil {
		return fmt.Errorf("record resize: %w", err)
	}
	if err := s.admitResize(tx, resize.ProjectID, resize.AppID, string(resize.Config.Tier)); err != nil {
		return err
	}
	// The recorded size follows the plan, not a developer's edit, so the version stays.
	if _, err := tx.Exec(`UPDATE apps SET doc = jsonb_set(doc, '{tier}', to_jsonb($3::text)) WHERE project_id = $1 AND id = $2`,
		resize.ProjectID, resize.AppID, string(resize.Config.Tier)); err != nil {
		return fmt.Errorf("record app tier: %w", err)
	}
	return tx.Commit()
}

func (s *PostgresDeployStore) RecordSwitch(record SwitchRecord) error {
	switched := record.Entry
	if switched == nil || record.App == nil {
		return fmt.Errorf("a switch is recorded with its entry and the app that follows it")
	}
	if err := record.App.Validate(); err != nil {
		return err
	}
	if switched.Kind != DeployKindDeploy || switched.Status != DeployStatusSucceeded || switched.FinishedAt == nil || switched.RedeployOf == "" {
		return fmt.Errorf("a switch is recorded as a finished %s entry that names the deploy it went back to", DeployKindDeploy)
	}
	spec, err := json.Marshal(switched.Spec)
	if err != nil {
		return fmt.Errorf("marshal switch spec: %w", err)
	}
	config, err := json.Marshal(switched.Config)
	if err != nil {
		return fmt.Errorf("marshal switch config: %w", err)
	}
	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("begin switch transaction: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck // rollback after a commit is a no-op

	if _, err := tx.Exec(`SELECT pg_advisory_xact_lock($1, hashtext($2))`, deployLockSpace, switched.AppID); err != nil {
		return fmt.Errorf("lock app deploy slot: %w", err)
	}
	if err := lockAppForDeploy(tx, switched.ProjectID, switched.AppID); err != nil {
		return err
	}
	if err := tx.QueryRow(`SELECT COALESCE(max(revision), 0) + 1 FROM app_deploys WHERE app_id = $1`, switched.AppID).
		Scan(&switched.Revision); err != nil {
		return fmt.Errorf("count app deploys: %w", err)
	}
	const q = `
INSERT INTO app_deploys (id, app_id, project_id, revision, image, spec, config, redeploy_of, status, created_by, created_at, finished_at,
                         kind, source, commit_sha, image_ref, digest, container_id)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17,
        (SELECT container_id FROM apps WHERE project_id = $3 AND id = $2))`
	if _, err := tx.Exec(q, switched.ID, switched.AppID, switched.ProjectID, switched.Revision, switched.Image, spec, config,
		switched.RedeployOf, switched.Status, switched.CreatedBy, switched.CreatedAt, switched.FinishedAt, switched.Kind,
		nullIfEmpty(switched.Source), nullIfEmpty(switched.CommitSHA), nullIfEmpty(switched.ImageRef), nullIfEmpty(switched.Digest)); err != nil {
		return fmt.Errorf("record switch: %w", err)
	}
	if err := retireReport(tx, record.RetiredID, record.RetiredReport); err != nil {
		return err
	}
	if err := updateAppInTx(tx, s.budget, record.App, record.ExpectedVersion); err != nil {
		return err
	}
	// The switch is a finished deploy too, and the write above keeps what was recorded before it.
	if err := recordDeployedStatus(tx, switched.ProjectID, switched.AppID, record.App.Status, switched.Status); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *PostgresDeployStore) AdmitSwitch(app *App) error {
	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("begin switch admission: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck // nothing is written: the transaction only reads

	var held []byte
	var status string
	err = tx.QueryRow(`SELECT doc, status FROM apps WHERE project_id = $1 AND id = $2`, app.ProjectID, app.ID).Scan(&held, &status)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrAppNotFound
	}
	if err != nil {
		return fmt.Errorf("read app for switch admission: %w", err)
	}
	next := *app
	next.Status = status
	blob, err := json.Marshal(&next)
	if err != nil {
		return fmt.Errorf(errMarshalApp, err)
	}
	return admitApp(context.Background(), s.budget, tx, app.ProjectID, func(context.Context) (planbudget.Size, error) {
		return growth(held, blob, status)
	})
}

// retireReport rewrites the report of the entry whose copies stopped serving, in the switch's transaction.
func retireReport(tx *sql.Tx, id string, report *DeployReport) error {
	if id == "" || report == nil {
		return nil
	}
	encoded, err := json.Marshal(report)
	if err != nil {
		return fmt.Errorf("marshal deploy report: %w", err)
	}
	if _, err := tx.Exec(`UPDATE app_deploys SET spec = jsonb_set(spec, '{report}', $2::jsonb, true) WHERE id = $1`, id, encoded); err != nil {
		return fmt.Errorf("retire the entry that stopped serving: %w", err)
	}
	return nil
}

func lockResumingApp(tx *sql.Tx, projectID, appID string) error {
	var status string
	err := tx.QueryRow(`SELECT status FROM apps WHERE project_id = $1 AND id = $2 FOR UPDATE`, projectID, appID).Scan(&status)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrAppNotFound
	}
	if err != nil {
		return fmt.Errorf("read app for resize: %w", err)
	}
	if status != StatusResuming {
		return domain.Refuse(ErrAppStatusConflict, statusItIs, status)
	}
	return nil
}

// lockAppForDeploy holds the app row for the rest of the transaction, so a
// pause, resume or deletion cannot start between this check and the insert.
func lockAppForDeploy(tx *sql.Tx, projectID, appID string) error {
	var status string
	err := tx.QueryRow(`SELECT status FROM apps WHERE project_id = $1 AND id = $2 FOR UPDATE`,
		projectID, appID).Scan(&status)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrAppNotFound
	}
	if err != nil {
		return fmt.Errorf("read app for deploy: %w", err)
	}
	if IsBusy(status) {
		return domain.Refuse(ErrAppBusy, statusItIs, status)
	}
	return nil
}

// nullIfEmpty lets an empty RedeployOf insert NULL rather than a value the
// foreign key to app_deploys(id) would reject.
func nullIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// Applies only from pending/rolling, so a late write is a silent no-op.
func (s *PostgresDeployStore) UpdateStatus(id, status, failureReason string, finishedAt *time.Time) error {
	_, err := s.db.Exec(
		`UPDATE app_deploys SET status = $2, failure_reason = NULLIF($3, ''), finished_at = $4
		 WHERE id = $1 AND status IN ($5, $6)`,
		id, status, failureReason, finishedAt, DeployStatusPending, DeployStatusRolling)
	if err != nil {
		return fmt.Errorf("update deploy status: %w", err)
	}
	return nil
}

// UpdateReport stores the report inside the deploy's spec document, beside what the deploy ran.
func (s *PostgresDeployStore) UpdateReport(id string, report *DeployReport) error {
	encoded, err := json.Marshal(report)
	if err != nil {
		return fmt.Errorf("marshal deploy report: %w", err)
	}
	if _, err := s.db.Exec(`UPDATE app_deploys SET spec = jsonb_set(spec, '{report}', $2::jsonb, true) WHERE id = $1`,
		id, encoded); err != nil {
		return fmt.Errorf("update deploy report: %w", err)
	}
	return nil
}

// OwnerHeartbeatFresh is how recent a replica's heartbeat must be for its claim to hold past the
// lease: a replica that is alive but slow to renew is never taken over.
const OwnerHeartbeatFresh = 2 * time.Minute

// claimTimeout bounds one claim round trip, so a stalled database cannot hold a renewal past its lease.
const claimTimeout = 5 * time.Second

// WithClaimDB makes claims go through db, a connection apart from the request pool: a renewal
// must not wait behind requests when that pool is exhausted, or the lease lapses under a live owner.
func (s *PostgresDeployStore) WithClaimDB(db *sql.DB) *PostgresDeployStore {
	if db != nil {
		s.claimDB = db
	}
	return s
}

func (s *PostgresDeployStore) claimsDB() *sql.DB {
	if s.claimDB != nil {
		return s.claimDB
	}
	return s.db
}

// ClaimWatch takes or renews the deploy's watch for owner, by the database's clock. Another
// owner's claim yields when the deploy was released, never claimed, or its lease lapsed and its
// replica has also stopped sending heartbeats. A live replica's heartbeat protects a lapsed claim
// for one more lease only: an owner that fenced itself and could not release must not hold the
// deploy until it restarts.
func (s *PostgresDeployStore) ClaimWatch(id, owner string, lease time.Duration) (bool, error) {
	ctx, cancel := context.WithTimeout(context.Background(), claimTimeout)
	defer cancel()
	result, err := s.claimsDB().ExecContext(ctx, `UPDATE app_deploys
		SET watch_owner = $2, watch_until = now() + make_interval(secs => $3)
		WHERE id = $1 AND status IN ($4, $5)
		  AND (watch_owner IS NULL OR watch_owner = '' OR watch_owner = $2 OR watch_until IS NULL
		       OR (watch_until < now() AND (watch_until < now() - make_interval(secs => $3) OR NOT EXISTS (
		             SELECT 1 FROM replica_heartbeats h
		             WHERE h.replica = app_deploys.watch_owner AND h.last_seen > now() - make_interval(secs => $6)))))`,
		id, owner, lease.Seconds(), DeployStatusPending, DeployStatusRolling, OwnerHeartbeatFresh.Seconds())
	if err != nil {
		return false, fmt.Errorf("claim deploy watch: %w", err)
	}
	claimed, err := result.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("claim deploy watch: %w", err)
	}
	return claimed == 1, nil
}

// ReleaseWatch gives the claim up, only when owner still holds it. The deploy stays marked as
// claimed, so a replica sweeping next takes it at once rather than waiting out a grace.
func (s *PostgresDeployStore) ReleaseWatch(id, owner string) error {
	ctx, cancel := context.WithTimeout(context.Background(), claimTimeout)
	defer cancel()
	if _, err := s.claimsDB().ExecContext(ctx, `UPDATE app_deploys SET watch_owner = '', watch_until = NULL WHERE id = $1 AND watch_owner = $2`, id, owner); err != nil {
		return fmt.Errorf("release deploy watch: %w", err)
	}
	return nil
}

// recordDeployedStatus writes the app's status as a deploy observed it. A deploy that succeeded also drops why an
// earlier pause, resume or deletion did not complete: it is no longer true of the app (EXC-1382). One that succeeded
// with no copies is its owner's pause; one we stopped because its disk is too large for the plan failed. An app that runs
// was stopped by nobody: the database takes the name away (migration app_forget_stopper), whichever server wrote it.
func recordDeployedStatus(tx *sql.Tx, projectID, appID, appStatus, deployStatus string) error {
	if _, err := tx.Exec(
		`UPDATE apps SET status = $3, doc = (CASE WHEN $4::boolean THEN doc - 'lifecycleFailure' ELSE doc END)
		 || jsonb_build_object('status', $3::text) || CASE WHEN $4::boolean AND $3::text = $5::text
		 THEN jsonb_build_object('stoppedBy', $6::text) ELSE '{}'::jsonb END WHERE project_id = $1 AND id = $2`,
		projectID, appID, appStatus, deployStatus == DeployStatusSucceeded, StatusStopped, string(StopByOwner)); err != nil {
		return fmt.Errorf("record app status: %w", err)
	}
	return nil
}

// Finish leaves the app's version alone: the status is observed state, not a
// change to the record a developer's If-Match is checked against.
func (s *PostgresDeployStore) Finish(id, status, failureReason string, finishedAt time.Time, appStatus string) error {
	if appStatus != "" && !validStatuses[appStatus] {
		return fmt.Errorf("unknown app status: %q", appStatus)
	}
	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("begin deploy finish transaction: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck // rollback after a commit is a no-op

	// The app row is locked before the deploy row, the order Transition takes them in.
	if _, err := tx.Exec(
		`SELECT 1 FROM apps WHERE (project_id, id) = (SELECT project_id, app_id FROM app_deploys WHERE id = $1) FOR UPDATE`,
		id); err != nil {
		return fmt.Errorf("lock app for deploy finish: %w", err)
	}

	var projectID, appID string
	err = tx.QueryRow(
		`UPDATE app_deploys SET status = $2, failure_reason = NULLIF($3, ''), finished_at = $4
		 WHERE id = $1 AND status IN ($5, $6) RETURNING project_id, app_id`,
		id, status, failureReason, finishedAt, DeployStatusPending, DeployStatusRolling).Scan(&projectID, &appID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("finish deploy: %w", err)
	}
	if appStatus == "" {
		return tx.Commit()
	}
	if err := recordDeployedStatus(tx, projectID, appID, appStatus, status); err != nil {
		return err
	}
	return tx.Commit()
}

// FinishCanary ends a canary deploy as succeeded (promoted) or aborted, with the app status it observed, only
// while it is still a canary: of a promote and an abort that race, one writes and the other is told false.
func (s *PostgresDeployStore) FinishCanary(id, status, failureReason string, finishedAt time.Time, appStatus string) (bool, error) {
	if status != DeployStatusSucceeded && status != DeployStatusAborted {
		return false, fmt.Errorf("a canary ends %s or %s, not %q", DeployStatusSucceeded, DeployStatusAborted, status)
	}
	if appStatus != "" && !validStatuses[appStatus] {
		return false, fmt.Errorf("unknown app status: %q", appStatus)
	}
	tx, err := s.db.Begin()
	if err != nil {
		return false, fmt.Errorf("begin canary finish transaction: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck // rollback after a commit is a no-op

	if _, err := tx.Exec(
		`SELECT 1 FROM apps WHERE (project_id, id) = (SELECT project_id, app_id FROM app_deploys WHERE id = $1) FOR UPDATE`,
		id); err != nil {
		return false, fmt.Errorf("lock app for canary finish: %w", err)
	}
	var projectID, appID string
	err = tx.QueryRow(
		`UPDATE app_deploys SET status = $2, failure_reason = NULLIF($3, ''), finished_at = $4
		 WHERE id = $1 AND status = $5 RETURNING project_id, app_id`,
		id, status, failureReason, finishedAt, DeployStatusCanary).Scan(&projectID, &appID)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("finish canary: %w", err)
	}
	if appStatus != "" {
		if err := recordDeployedStatus(tx, projectID, appID, appStatus, status); err != nil {
			return false, err
		}
	}
	return true, tx.Commit()
}

func (s *PostgresDeployStore) ListUnfinished() ([]*Deploy, error) {
	rows, err := s.db.Query(
		listUnfinishedDeploys, DeployStatusPending, DeployStatusRolling)
	if err != nil {
		return nil, fmt.Errorf("list unfinished deploys: %w", err)
	}
	defer rows.Close()
	out := make([]*Deploy, 0)
	for rows.Next() {
		deploy, err := scanDeploy(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, deploy)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, s.markClaimed(out)
}

// ListCanaries returns every deploy recorded as a running canary, oldest first.
func (s *PostgresDeployStore) ListCanaries() ([]*Deploy, error) {
	rows, err := s.db.Query(listCanaryDeploys, DeployStatusCanary)
	if err != nil {
		return nil, fmt.Errorf("list canary deploys: %w", err)
	}
	defer rows.Close()
	out := make([]*Deploy, 0)
	for rows.Next() {
		deploy, err := scanDeploy(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, deploy)
	}
	return out, rows.Err()
}

// markClaimed flags the deploys some replica has claimed.
func (s *PostgresDeployStore) markClaimed(deploys []*Deploy) error {
	rows, err := s.db.Query(`SELECT id FROM app_deploys WHERE status IN ($1, $2) AND watch_owner IS NOT NULL`, DeployStatusPending, DeployStatusRolling)
	if err != nil {
		return fmt.Errorf("list claimed deploys: %w", err)
	}
	defer rows.Close()
	claimed := map[string]bool{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return fmt.Errorf("list claimed deploys: %w", err)
		}
		claimed[id] = true
	}
	for _, deploy := range deploys {
		deploy.Claimed = claimed[deploy.ID]
	}
	return rows.Err()
}

func (s *PostgresDeployStore) ListByApp(projectID, appID string, limit int) ([]*Deploy, error) {
	if err := ValidateProjectID(projectID); err != nil {
		return nil, err
	}
	if err := ValidateID(appID); err != nil {
		return nil, err
	}
	// LIMIT NULL is no limit.
	var rowLimit any
	if limit > 0 {
		rowLimit = limit
	}
	rows, err := s.db.Query(listAppDeploys, projectID, appID, rowLimit)
	if err != nil {
		return nil, fmt.Errorf("list deploys: %w", err)
	}
	defer rows.Close()

	out := make([]*Deploy, 0)
	for rows.Next() {
		deploy, err := scanDeploy(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, deploy)
	}
	return out, rows.Err()
}

func (s *PostgresDeployStore) HasDeployedURL(projectID, appID, url string) (bool, error) {
	if err := ValidateProjectID(projectID); err != nil {
		return false, err
	}
	if err := ValidateID(appID); err != nil {
		return false, err
	}
	var found bool
	err := s.db.QueryRow(
		`SELECT EXISTS (SELECT 1 FROM app_deploys WHERE project_id = $1 AND app_id = $2 AND spec->>'url' = $3)`,
		projectID, appID, url).Scan(&found)
	if err != nil {
		return false, fmt.Errorf("look up the app's deployed addresses: %w", err)
	}
	return found, nil
}

func (s *PostgresDeployStore) RanUnderOtherName(projectID, appID, name string) (bool, error) {
	var found bool
	err := s.db.QueryRow(`
SELECT EXISTS (SELECT 1 FROM app_deploys WHERE project_id = $1 AND app_id = $2 AND COALESCE(spec->>'appName', '') <> $3
	AND revision >= COALESCE((SELECT max(revision) FROM app_deploys WHERE project_id = $1 AND app_id = $2 AND status = $4), 0))`,
		projectID, appID, name, DeployStatusSucceeded).Scan(&found)
	if err != nil {
		return false, fmt.Errorf("look up the names the app was deployed under: %w", err)
	}
	return found, nil
}

func (s *PostgresDeployStore) GetLatest(projectID, appID string) (*Deploy, error) {
	deploys, err := s.ListByApp(projectID, appID, 1)
	if err != nil {
		return nil, err
	}
	if len(deploys) == 0 {
		return nil, nil
	}
	return deploys[0], nil
}

func (s *PostgresDeployStore) GetLastSucceeded(projectID, appID string) (*Deploy, error) {
	if err := ValidateProjectID(projectID); err != nil {
		return nil, err
	}
	if err := ValidateID(appID); err != nil {
		return nil, err
	}
	deploy, err := scanDeploy(s.db.QueryRow(getLastSucceededDeploy, projectID, appID, DeployStatusSucceeded))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("last succeeded deploy: %w", err)
	}
	return deploy, nil
}

// Get returns nil, not an error, when id belongs to another app or project or
// does not exist — the caller cannot tell those apart from the row alone, and
// should not need to.
func (s *PostgresDeployStore) Get(projectID, appID, id string) (*Deploy, error) {
	if err := ValidateProjectID(projectID); err != nil {
		return nil, err
	}
	if err := ValidateID(appID); err != nil {
		return nil, err
	}
	row := s.db.QueryRow(
		getAppDeploy, id, appID, projectID)
	deploy, err := scanDeploy(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return deploy, nil
}

const (
	listUnfinishedDeploys = `SELECT id, app_id, project_id, revision, image, spec, config, redeploy_of, status, failure_reason,
       created_by, created_at, finished_at, kind, source, commit_sha, image_ref, digest
FROM app_deploys WHERE status IN ($1, $2) ORDER BY created_at`
	listCanaryDeploys = `SELECT id, app_id, project_id, revision, image, spec, config, redeploy_of, status, failure_reason,
       created_by, created_at, finished_at, kind, source, commit_sha, image_ref, digest
FROM app_deploys WHERE status = $1 ORDER BY created_at`
	listAppDeploys = `SELECT id, app_id, project_id, revision, image, spec, config, redeploy_of, status, failure_reason,
       created_by, created_at, finished_at, kind, source, commit_sha, image_ref, digest
FROM app_deploys WHERE project_id = $1 AND app_id = $2 ORDER BY revision DESC LIMIT $3`
	getLastSucceededDeploy = `SELECT id, app_id, project_id, revision, image, spec, config, redeploy_of, status, failure_reason,
       created_by, created_at, finished_at, kind, source, commit_sha, image_ref, digest
FROM app_deploys WHERE project_id = $1 AND app_id = $2 AND status = $3 ORDER BY revision DESC LIMIT 1`
	getAppDeploy = `SELECT id, app_id, project_id, revision, image, spec, config, redeploy_of, status, failure_reason,
       created_by, created_at, finished_at, kind, source, commit_sha, image_ref, digest
FROM app_deploys WHERE id = $1 AND app_id = $2 AND project_id = $3`
)

type rowScanner interface {
	Scan(dest ...any) error
}

func scanDeploy(row rowScanner) (*Deploy, error) {
	var d Deploy
	var spec, config []byte
	var failureReason, redeployOf, source, commitSHA, imageRef, digest sql.NullString
	var finishedAt sql.NullTime
	if err := row.Scan(&d.ID, &d.AppID, &d.ProjectID, &d.Revision, &d.Image, &spec, &config, &redeployOf,
		&d.Status, &failureReason, &d.CreatedBy, &d.CreatedAt, &finishedAt, &d.Kind,
		&source, &commitSHA, &imageRef, &digest); err != nil {
		return nil, fmt.Errorf("scan deploy: %w", err)
	}
	if err := json.Unmarshal(spec, &d.Spec); err != nil {
		return nil, fmt.Errorf("unmarshal deploy spec: %w", err)
	}
	if err := json.Unmarshal(config, &d.Config); err != nil {
		return nil, fmt.Errorf("unmarshal deploy config: %w", err)
	}
	d.Spec.Report.nameCopies()
	d.RedeployOf = redeployOf.String
	d.Source, d.CommitSHA, d.ImageRef, d.Digest = source.String, commitSHA.String, imageRef.String, digest.String
	d.FailureReason = failureReason.String
	if finishedAt.Valid {
		d.FinishedAt = &finishedAt.Time
	}
	return &d, nil
}

// admitDeploy admits a deploy as the app running at its record's replicas: a
// stopped app that is deployed takes its CPU and memory back, a running one costs nothing more.
func (s *PostgresDeployStore) admitDeploy(tx *sql.Tx, projectID, appID string) error {
	return admitApp(context.Background(), s.budget, tx, projectID, func(ctx context.Context) (planbudget.Size, error) {
		var doc []byte
		var deploying bool
		if err := tx.QueryRowContext(ctx, `
			SELECT doc, EXISTS (SELECT 1 FROM app_deploys r WHERE r.project_id = apps.project_id AND r.app_id = apps.id AND r.status IN ($3, $4))
			FROM apps WHERE project_id = $1 AND id = $2`, projectID, appID, DeployStatusPending, DeployStatusRolling).Scan(&doc, &deploying); err != nil {
			return planbudget.Size{}, fmt.Errorf("read app for deploy: %w", err)
		}
		held, err := planbudget.ReservedAppNow(doc, deploying)
		if err != nil {
			return planbudget.Size{}, err
		}
		next, err := planbudget.ReservedAppAs(doc, StatusRunning)
		if err != nil {
			return planbudget.Size{}, err
		}
		return next.Sub(held), nil
	})
}

// admitResize admits the size a plan change gives the app: a bigger tier is growth.
func (s *PostgresDeployStore) admitResize(tx *sql.Tx, projectID, appID, tier string) error {
	return admitApp(context.Background(), s.budget, tx, projectID, func(ctx context.Context) (planbudget.Size, error) {
		var doc, resized []byte
		if err := tx.QueryRowContext(ctx,
			`SELECT doc, jsonb_set(doc, '{tier}', to_jsonb($3::text)) FROM apps WHERE project_id = $1 AND id = $2`,
			projectID, appID, tier).Scan(&doc, &resized); err != nil {
			return planbudget.Size{}, fmt.Errorf("read app for resize: %w", err)
		}
		held, err := planbudget.ReservedApp(doc)
		if err != nil {
			return planbudget.Size{}, err
		}
		next, err := planbudget.ReservedApp(resized)
		if err != nil {
			return planbudget.Size{}, err
		}
		return next.Sub(held), nil
	})
}
