package accountdelete

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/lib/pq"
)

const (
	saveConfirmSQL = `INSERT INTO account_deletions (user_id, status, requested_by, due_at, confirm_hash, delete_now) VALUES ($1, 'confirming', 'self', $3, $2, $4) ON CONFLICT (user_id) DO UPDATE SET confirm_hash = EXCLUDED.confirm_hash, due_at = EXCLUDED.due_at, delete_now = EXCLUDED.delete_now, requested_at = now() WHERE account_deletions.status = 'confirming'`
	switchOffSQL   = `UPDATE users SET active = false, updated_at = $2, credential_generation = credential_generation + 1 WHERE id = $1`
	recordSQL      = `INSERT INTO account_deletions (user_id, status, requested_by, requested_at, due_at, cancel_hash, confirm_hash, scheduled_projects, delete_now) VALUES ($1, 'pending', $2, $3, $4, NULLIF($5, ''), NULL, $6, $7) ON CONFLICT (user_id) DO UPDATE SET status = 'pending', requested_by = EXCLUDED.requested_by, requested_at = CASE WHEN account_deletions.status = 'pending' AND account_deletions.requested_by = 'self' THEN account_deletions.requested_at ELSE EXCLUDED.requested_at END, customer_requested = account_deletions.status = 'pending' AND account_deletions.requested_by = 'self', link_owed = false, due_at = EXCLUDED.due_at, cancel_hash = EXCLUDED.cancel_hash, confirm_hash = NULL, now_confirm_by = NULL, delete_now = EXCLUDED.delete_now, scheduled_projects = CASE WHEN account_deletions.status = 'pending' THEN ARRAY(SELECT DISTINCT unnest(account_deletions.scheduled_projects || EXCLUDED.scheduled_projects)) ELSE EXCLUDED.scheduled_projects END, queued_projects = CASE WHEN account_deletions.status = 'pending' THEN account_deletions.queued_projects ELSE '{}' END, busy_until = NULL, busy_token = NULL, busy_since = NULL WHERE account_deletions.status = 'confirming' OR (account_deletions.status = 'pending' AND account_deletions.requested_by = 'self' AND EXCLUDED.requested_by <> 'self' AND EXISTS (SELECT 1 FROM abuse_suspensions s WHERE s.user_id = account_deletions.user_id))`
	lockKeysSQL    = `SELECT 1 FROM service_account_keys WHERE created_by = $1 FOR UPDATE`
	endTokensSQL   = `DELETE FROM access_tokens WHERE user_id = $1`
	revokeSSHSQL   = `UPDATE ssh_keys SET revoked_at = $2 WHERE user_id = $1 AND revoked_at IS NULL`
	dropSSHWaitSQL = `DELETE FROM ssh_key_pending WHERE user_id = $1`
	dropInvitesSQL = `DELETE FROM pending_invites WHERE invited_by = $1`
	// Each revoke returns what it revoked, with the org it acted in, so the list is exactly what went.
	revokeS3SQL      = `WITH gone AS (DELETE FROM storage_s3_keys WHERE created_by = $1 RETURNING id, name, project_id, access_key_id, created_at) SELECT g.id, g.name, g.project_id, COALESCE(d.org_id, p.org_id, ''), g.access_key_id FROM gone g LEFT JOIN database_instances d ON d.project_id = g.project_id LEFT JOIN projects p ON p.id = g.project_id ORDER BY g.created_at, g.id`
	revokeDeploySQL  = `WITH gone AS (DELETE FROM site_deploy_tokens WHERE created_by = $1 RETURNING id, name, project_id, created_at) SELECT g.id, g.name, g.project_id, COALESCE(d.org_id, p.org_id, ''), '' FROM gone g LEFT JOIN database_instances d ON d.project_id = g.project_id LEFT JOIN projects p ON p.id = g.project_id ORDER BY g.created_at, g.id`
	revokeServiceSQL = `WITH gone AS (UPDATE service_account_keys SET status = 'revoked', revoked_at = $2 WHERE created_by = $1 AND status = 'active' RETURNING key_id, name, service_account_id, created_at) SELECT g.key_id, g.name, '', a.org_id, '' FROM gone g JOIN service_accounts a ON a.id = g.service_account_id ORDER BY g.created_at, g.key_id`
	// Same test as the change-of-address undo: a confirmed change whose undo link still works.
	emailUndoOpenSQL = `SELECT EXISTS (SELECT 1 FROM studio_email_changes WHERE user_id = $1 AND confirmed_at IS NOT NULL AND reverted_at IS NULL AND revert_expires_at > $2)`
	teamOwnersSQL    = `SELECT o.id, o.name, u.email FROM orgs o JOIN org_members m ON m.org_id = o.id AND m.role = 'owner' JOIN users u ON u.id = m.user_id WHERE o.id = ANY($1) AND m.user_id <> $2 AND u.active ORDER BY o.id, u.email`
)

// SaveDeletionConfirm opens the confirmation an account with no password needs; a pending deletion refuses it.
func (s *PostgresStore) SaveDeletionConfirm(ctx context.Context, userID, confirmHash string, confirmBy time.Time, deleteNow bool) error {
	if err := refuseOpenEmailUndo(ctx, s.db, userID, time.Now()); err != nil {
		return err
	}
	result, err := s.db.ExecContext(ctx, saveConfirmSQL, userID, confirmHash, confirmBy, deleteNow)
	if err != nil {
		return fmt.Errorf("save deletion confirmation: %w", err)
	}
	if n, err := result.RowsAffected(); err != nil || n == 0 {
		return ErrAlreadyPending
	}
	return nil
}

// RequestDeletion refuses or records the deletion in one transaction: the
// account is switched off and every credential it holds or made is revoked.
func (s *PostgresStore) RequestDeletion(ctx context.Context, req Request) (*Revoked, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin deletion: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	holdings, user, err := readHoldings(ctx, tx, req.UserID, true)
	if err != nil {
		return nil, err
	}
	confirmedNow, err := checkConfirmation(ctx, tx, req)
	if err != nil {
		return nil, err
	}
	if err := keepDeleteNow(ctx, tx, &req); err != nil {
		return nil, err
	}
	if confirmedNow || req.DeleteNow {
		// No grace period, so nothing to cancel: the deletion is due now and no cancel link exists.
		req.DeleteNow, req.DueAt, req.CancelHash = true, req.Now, ""
	}
	if req.RequestedBy == RequestedBySelf {
		if err := refuseOpenEmailUndo(ctx, tx, req.UserID, req.Now); err != nil {
			return nil, err
		}
	}
	if err := Refuse(holdings, req.RefuseSuspended); err != nil {
		return nil, err
	}
	revoked, err := revokeAll(ctx, tx, req, holdings)
	if err != nil {
		return nil, err
	}
	revoked.Email, revoked.DeleteNow = user.email, req.DeleteNow
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit deletion: %w", err)
	}
	return revoked, nil
}

// refuseOpenEmailUndo keeps the holder's own deletion out while an undo of a change of address
// could still give the account back: its cancel link would go to the moved-to address.
func refuseOpenEmailUndo(ctx context.Context, q querier, userID string, now time.Time) error {
	var open bool
	if err := q.QueryRowContext(ctx, emailUndoOpenSQL, userID, now).Scan(&open); err != nil {
		return fmt.Errorf("check for an open change of address: %w", err)
	}
	if open {
		return ErrEmailUndoOpen
	}
	return nil
}

// checkConfirmation spends nothing itself: the record that follows clears the confirmation. It answers the choice
// the confirmation carries, delete now or not.
func checkConfirmation(ctx context.Context, tx *sql.Tx, req Request) (deleteNow bool, err error) {
	if req.ConfirmHash == "" {
		return false, nil
	}
	var status, confirmHash string
	var confirmBy time.Time
	err = tx.QueryRowContext(ctx, lockConfirmSQL, req.UserID).Scan(&status, &confirmHash, &confirmBy, &deleteNow)
	if errors.Is(err, sql.ErrNoRows) || err == nil && (status != statusConfirming || confirmHash != req.ConfirmHash || !confirmBy.After(req.Now)) {
		return false, ErrTokenInvalid
	}
	return deleteNow, err
}

func revokeAll(ctx context.Context, tx *sql.Tx, req Request, holdings *Holdings) (*Revoked, error) {
	revoked := &Revoked{OrgOwners: map[string][]string{}, OrgNames: map[string]string{}}
	// A staff deletion of an account that had asked itself: the holder's date stays the one day 20 counts from.
	revoked.TakenOver = req.RequestedBy != RequestedBySelf && holdings.PendingDue != nil && holdings.PendingSelf
	recorded := 0
	// A project already going was the holder's own delete: not this request's to schedule or a cancel's to restore.
	// A deletion with no grace period takes those too: nothing waits 7 days.
	for _, project := range holdings.Projects {
		if req.DeleteNow || !ownDeletionUnderway(project) {
			revoked.Scheduled = append(revoked.Scheduled, project.ID)
		}
	}
	steps := []step{
		{"switch the account off", switchOffSQL, []any{req.UserID, req.Now}, nil},
		{"record the deletion", recordSQL, []any{req.UserID, req.RequestedBy, req.Now, req.DueAt, req.CancelHash, pq.Array(nonNil(revoked.Scheduled)), req.DeleteNow}, &recorded},
		// Keys before tokens, the order the undo of an address change takes them in, so the two cannot deadlock.
		{"lock the service account keys", lockKeysSQL, []any{req.UserID}, nil},
		{"end sessions and access tokens", endTokensSQL, []any{req.UserID}, &revoked.Sessions},
		{"revoke ssh keys", revokeSSHSQL, []any{req.UserID, req.Now}, &revoked.SSHKeys},
		{"drop ssh keys waiting for confirmation", dropSSHWaitSQL, []any{req.UserID}, nil},
		{"drop the invites the account sent", dropInvitesSQL, []any{req.UserID}, nil},
	}
	if err := runSteps(ctx, tx, steps); err != nil {
		return nil, err
	}
	if recorded != 1 {
		// The row is held by another deletion of the account, pending or restoring: one at a time.
		return nil, ErrRestoring
	}
	for _, list := range []struct {
		kind, query string
		args        []any
	}{{KeyS3, revokeS3SQL, []any{req.UserID}}, {KeySiteDeploy, revokeDeploySQL, []any{req.UserID}}, {KeyServiceAccount, revokeServiceSQL, []any{req.UserID, req.Now}}} {
		keys, err := scanKeys(ctx, tx, list.kind, list.query, list.args...)
		if err != nil {
			return nil, err
		}
		revoked.Keys = append(revoked.Keys, keys...)
	}
	return revoked, teamOwners(ctx, tx, req.UserID, revoked)
}

// step is one write of a request; count, when set, receives the rows it touched.
type step struct {
	what  string
	query string
	args  []any
	count *int
}

func runSteps(ctx context.Context, tx *sql.Tx, steps []step) error {
	for _, st := range steps {
		result, err := tx.ExecContext(ctx, st.query, st.args...)
		if err != nil {
			return fmt.Errorf("%s: %w", st.what, err)
		}
		if st.count == nil {
			continue
		}
		n, err := result.RowsAffected()
		if err != nil {
			return fmt.Errorf("%s: %w", st.what, err)
		}
		*st.count = int(n)
	}
	return nil
}

// teamOwners names, for each org a revoked key acted in, the org's other owners to mail.
func teamOwners(ctx context.Context, tx *sql.Tx, userID string, revoked *Revoked) error {
	var orgIDs []string
	seen := map[string]bool{}
	for _, key := range revoked.Keys {
		if key.OrgID != "" && !seen[key.OrgID] {
			seen[key.OrgID] = true
			orgIDs = append(orgIDs, key.OrgID)
		}
	}
	if len(orgIDs) == 0 {
		return nil
	}
	rows, err := tx.QueryContext(ctx, teamOwnersSQL, pq.Array(orgIDs), userID)
	if err != nil {
		return fmt.Errorf("read team owners: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var orgID, name, email string
		if err := rows.Scan(&orgID, &name, &email); err != nil {
			return err
		}
		revoked.OrgNames[orgID] = name
		revoked.OrgOwners[orgID] = append(revoked.OrgOwners[orgID], email)
	}
	return rows.Err()
}

func nonNil(values []string) []string {
	if values == nil {
		return []string{}
	}
	return values
}

const pendingDeleteNowSQL = `SELECT delete_now FROM account_deletions WHERE user_id = $1 AND status = 'pending'`

// keepDeleteNow carries the holder's "delete now" into a staff deletion that takes theirs over: nothing they asked
// to have at once starts waiting again (EXC-1134).
func keepDeleteNow(ctx context.Context, tx *sql.Tx, req *Request) error {
	if req.RequestedBy == RequestedBySelf {
		return nil
	}
	var chosen bool
	err := tx.QueryRowContext(ctx, pendingDeleteNowSQL, req.UserID).Scan(&chosen)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	req.DeleteNow = req.DeleteNow || chosen
	return err
}
