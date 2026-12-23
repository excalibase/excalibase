package accountdelete

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/lib/pq"
)

// The reads a preview and a request share. Each runs on the pool for a
// preview and inside the request's transaction, after its locks, for a request.
const (
	userStateSQL = `SELECT u.email, u.role, EXISTS (SELECT 1 FROM abuse_suspensions s WHERE s.user_id = u.id) FROM users u WHERE u.id = $1`
	lockUserSQL  = `SELECT u.email, u.role, EXISTS (SELECT 1 FROM abuse_suspensions s WHERE s.user_id = u.id) FROM users u WHERE u.id = $1 FOR UPDATE OF u`
	// Platform admins other than the account who can still sign in, locked so two admins deleting each other both see the other.
	otherAdminsSQL = `SELECT id FROM users WHERE role = 'platform_admin' AND kind <> 'service' AND active AND id <> $1 ORDER BY id FOR UPDATE`
	pendingSQL     = `SELECT status, COALESCE(confirm_hash, ''), due_at, requested_by = 'self' FROM account_deletions WHERE user_id = $1`
	lockPendingSQL = `SELECT status, COALESCE(confirm_hash, ''), due_at, requested_by = 'self' FROM account_deletions WHERE user_id = $1 FOR UPDATE`
	lockConfirmSQL = `SELECT status, COALESCE(confirm_hash, ''), due_at, delete_now FROM account_deletions WHERE user_id = $1 FOR UPDATE`
	// Members of an org besides the account, counting project-only members.
	ownedOrgsSQL     = `SELECT o.id, o.name, (SELECT count(*) FROM (SELECT m.user_id FROM org_members m WHERE m.org_id = o.id UNION SELECT p.user_id FROM project_members p WHERE p.org_id = o.id) other WHERE other.user_id <> $1) FROM orgs o WHERE o.owner_id = $1 ORDER BY o.created_at, o.id`
	lockOwnedOrgsSQL = `SELECT id FROM orgs WHERE owner_id = $1 ORDER BY id FOR UPDATE`
	ownedProjectsSQL = `SELECT d.project_id, COALESCE(d.project_name, ''), d.org_id, d.status, COALESCE(d.deletion_protection, false), d.pause_reason FROM database_instances d JOIN orgs o ON o.id = d.org_id WHERE o.owner_id = $1 ORDER BY d.org_id, d.project_id`
	// Containers the database deletes never remove: a native one outlives its databases, and one with no database
	// is empty or was kept for its apps and sites. Each keeps the org, so the deletion refuses them up front.
	unscheduledProjectsSQL = `SELECT p.id, p.name, p.org_id, p.status, false, '' FROM projects p JOIN orgs o ON o.id = p.org_id WHERE o.owner_id = $1 AND (p.native OR NOT EXISTS (SELECT 1 FROM database_instances d WHERE d.container_id = p.id)) ORDER BY p.org_id, p.id`
	s3KeysSQL              = `SELECT k.id, k.name, k.project_id, COALESCE(d.org_id, p.org_id, ''), k.access_key_id FROM storage_s3_keys k LEFT JOIN database_instances d ON d.project_id = k.project_id LEFT JOIN projects p ON p.id = k.project_id WHERE k.created_by = $1 ORDER BY k.created_at, k.id`
	deployTokensSQL        = `SELECT t.id, t.name, t.project_id, COALESCE(d.org_id, p.org_id, ''), '' FROM site_deploy_tokens t LEFT JOIN database_instances d ON d.project_id = t.project_id LEFT JOIN projects p ON p.id = t.project_id WHERE t.created_by = $1 ORDER BY t.created_at, t.id`
	serviceKeysSQL         = `SELECT k.key_id, k.name, '', a.org_id, '' FROM service_account_keys k JOIN service_accounts a ON a.id = k.service_account_id WHERE k.created_by = $1 AND k.status = 'active' ORDER BY k.created_at, k.key_id`
)

const (
	statusPending       = "pending"
	statusConfirming    = "confirming"
	statusRestoring     = "restoring"
	platformAdminRole   = "platform_admin"
	foreignKeyViolation = "23503"
	lockNotAvailable    = "55P03"
)

// querier is what a read needs from the pool or a transaction.
type querier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

// PostgresStore keeps account deletions in the platform database.
type PostgresStore struct {
	db         *sql.DB
	lease      time.Duration
	grantOwner OwnerGrant
	// stuckLimit overrides stuckListLimit in tests.
	stuckLimit int
}

// NewPostgresStore returns the store over the platform database.
func NewPostgresStore(db *sql.DB) *PostgresStore { return &PostgresStore{db: db} }

// DeletionHoldings reads what a deletion of the account would touch.
func (s *PostgresStore) DeletionHoldings(ctx context.Context, userID string) (*Holdings, error) {
	holdings, _, err := readHoldings(ctx, s.db, userID, false)
	return holdings, err
}

type userState struct {
	email string
	role  string
}

// readHoldings reads the holdings; locked takes the row locks a request needs first.
func readHoldings(ctx context.Context, q querier, userID string, locked bool) (*Holdings, *userState, error) {
	stateSQL, pendSQL := userStateSQL, pendingSQL
	if locked {
		stateSQL, pendSQL = lockUserSQL, lockPendingSQL
	}
	// Orgs before the account, the order IAM writes take them in (org, then users), so neither waits in a cycle.
	if locked {
		if err := lockRows(ctx, q, lockOwnedOrgsSQL, userID); err != nil {
			return nil, nil, err
		}
	}
	user := &userState{}
	holdings := &Holdings{}
	err := q.QueryRowContext(ctx, stateSQL, userID).Scan(&user.email, &user.role, &holdings.Suspended)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil, ErrNotFound
	}
	if err != nil {
		return nil, nil, fmt.Errorf("read account: %w", err)
	}
	if holdings.LastAdmin, err = lastAdmin(ctx, q, userID, user.role); err != nil {
		return nil, nil, err
	}
	if holdings.PendingDue, holdings.PendingSelf, holdings.Restoring, err = pendingDue(ctx, q, pendSQL, userID); err != nil {
		return nil, nil, err
	}
	if holdings.Orgs, err = ownedOrgs(ctx, q, userID); err != nil {
		return nil, nil, err
	}
	if holdings.Projects, err = soloProjects(ctx, q, ownedProjectsSQL, userID, holdings.SoloOrgs()); err != nil {
		return nil, nil, err
	}
	if holdings.Unscheduled, err = soloProjects(ctx, q, unscheduledProjectsSQL, userID, holdings.SoloOrgs()); err != nil {
		return nil, nil, err
	}
	for _, list := range []struct{ kind, query string }{{KeyS3, s3KeysSQL}, {KeySiteDeploy, deployTokensSQL}, {KeyServiceAccount, serviceKeysSQL}} {
		keys, err := scanKeys(ctx, q, list.kind, list.query, userID)
		if err != nil {
			return nil, nil, err
		}
		holdings.Keys = append(holdings.Keys, keys...)
	}
	return holdings, user, nil
}

func lockRows(ctx context.Context, q querier, query string, args ...any) error {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return fmt.Errorf("lock rows: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		// Reading the rows is what holds their locks; nothing else is needed from them.
	}
	return rows.Err()
}

func lastAdmin(ctx context.Context, q querier, userID, role string) (bool, error) {
	if role != platformAdminRole {
		return false, nil
	}
	rows, err := q.QueryContext(ctx, otherAdminsSQL, userID)
	if err != nil {
		return false, fmt.Errorf("read other admins: %w", err)
	}
	defer rows.Close()
	others := 0
	for rows.Next() {
		others++
	}
	return others == 0, rows.Err()
}

// pendingDue reads the account's deletion: its due time while pending, and whether a cancel is still restoring.
func pendingDue(ctx context.Context, q querier, query, userID string) (due *time.Time, self, restoring bool, err error) {
	var status, confirmHash string
	var dueAt time.Time
	err = q.QueryRowContext(ctx, query, userID).Scan(&status, &confirmHash, &dueAt, &self)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil, false, false, nil
	case err != nil:
		return nil, false, false, fmt.Errorf("read pending deletion: %w", err)
	case status != statusPending:
		return nil, false, status == statusRestoring, nil
	}
	return &dueAt, self, false, nil
}

func ownedOrgs(ctx context.Context, q querier, userID string) ([]Org, error) {
	rows, err := q.QueryContext(ctx, ownedOrgsSQL, userID)
	if err != nil {
		return nil, fmt.Errorf("read owned orgs: %w", err)
	}
	defer rows.Close()
	orgs := []Org{}
	for rows.Next() {
		var org Org
		if err := rows.Scan(&org.ID, &org.Name, &org.OtherMembers); err != nil {
			return nil, err
		}
		orgs = append(orgs, org)
	}
	return orgs, rows.Err()
}

func soloProjects(ctx context.Context, q querier, query, userID string, solo []Org) ([]Project, error) {
	soloIDs := map[string]bool{}
	for _, org := range solo {
		soloIDs[org.ID] = true
	}
	rows, err := q.QueryContext(ctx, query, userID)
	if err != nil {
		return nil, fmt.Errorf("read owned projects: %w", err)
	}
	defer rows.Close()
	projects := []Project{}
	for rows.Next() {
		var project Project
		if err := rows.Scan(&project.ID, &project.Name, &project.OrgID, &project.Status, &project.Protected, &project.PauseReason); err != nil {
			return nil, err
		}
		if soloIDs[project.OrgID] {
			projects = append(projects, project)
		}
	}
	return projects, rows.Err()
}

func scanKeys(ctx context.Context, q querier, kind, query string, args ...any) ([]Key, error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("read %s keys: %w", kind, err)
	}
	defer rows.Close()
	keys := []Key{}
	for rows.Next() {
		key := Key{Kind: kind}
		if err := rows.Scan(&key.ID, &key.Name, &key.ProjectID, &key.OrgID, &key.AccessKeyID); err != nil {
			return nil, err
		}
		keys = append(keys, key)
	}
	return keys, rows.Err()
}

func isForeignKeyViolation(err error) bool { return hasCode(err, foreignKeyViolation) }

func isLockNotAvailable(err error) bool { return hasCode(err, lockNotAvailable) }

func hasCode(err error, code string) bool {
	var pqErr *pq.Error
	return errors.As(err, &pqErr) && string(pqErr.Code) == code
}
