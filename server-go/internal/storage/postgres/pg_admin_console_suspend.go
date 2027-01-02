package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/excalibase/provisioning-poc/internal/accountdelete"
	"github.com/excalibase/provisioning-poc/internal/adminconsole"
	"github.com/excalibase/provisioning-poc/internal/emailhash"
	"github.com/excalibase/provisioning-poc/internal/storage"

	"github.com/lib/pq"
)

func (a *AdminConsole) FindUser(ctx context.Context, id string) (*adminconsole.UserRef, error) {
	var user adminconsole.UserRef
	err := a.db.QueryRowContext(ctx, `
		SELECT u.id, u.email, u.role, u.active, s.user_id IS NOT NULL, s.mail_sent_at IS NOT NULL,
			CASE WHEN NOT d.delete_now THEN d.requested_at + make_interval(secs => $2) END, COALESCE(d.delete_now, false)
		FROM users u LEFT JOIN abuse_suspensions s ON s.user_id = u.id
		LEFT JOIN account_deletions d ON d.user_id = u.id AND d.status = 'pending' AND d.requested_by = 'self'
		WHERE u.id = $1 AND u.kind = 'human'`, id, accountdelete.PersonalDataDeadline.Seconds()).Scan(&user.ID, &user.Email, &user.Role, &user.Active, &user.Suspended, &user.MailSent, &user.DeletionOn, &user.DeletingNow)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &user, nil
}

const ownedAppsSQL = `
		SELECT a.project_id, a.id, a.name, a.status, COALESCE((a.doc->>'replicas')::int, 0), COALESCE(d.project_name, pc.name, '')
		FROM apps a
	LEFT JOIN projects pc ON pc.id = COALESCE(a.container_id, a.project_id)
	LEFT JOIN database_instances d ON d.project_id = a.project_id
		JOIN orgs o ON o.id = COALESCE(pc.org_id, d.org_id)
		WHERE o.owner_id = $1 AND a.preview_of IS NULL
		ORDER BY a.project_id, a.created_at, a.id`

// OwnedApps lists the apps in projects of orgs the account owns.
func (a *AdminConsole) OwnedApps(ctx context.Context, userID string) ([]adminconsole.OwnedApp, error) {
	rows, err := a.db.QueryContext(ctx, ownedAppsSQL, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []adminconsole.OwnedApp{}
	for rows.Next() {
		var app adminconsole.OwnedApp
		if err := rows.Scan(&app.ProjectID, &app.AppID, &app.Name, &app.Status, &app.Replicas, &app.ProjectName); err != nil {
			return nil, err
		}
		out = append(out, app)
	}
	return out, rows.Err()
}

// OwnedProjects lists the projects of the orgs the account owns. A project it
// merely created in someone else's org is not its to take down.
func (a *AdminConsole) OwnedProjects(ctx context.Context, userID string) ([]string, error) {
	rows, err := a.db.QueryContext(ctx, `
		SELECT di.project_id
		FROM database_instances di
		JOIN orgs o ON o.id = di.org_id
		WHERE o.owner_id = $1
		ORDER BY di.project_id`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// Suspend blocks the account, writes the reason and records the apps it is
// about to stop, all or nothing.
func (a *AdminConsole) Suspend(ctx context.Context, suspension adminconsole.Suspension, apps []adminconsole.SuspendedApp) error {
	return a.inTx(ctx, func(tx *sql.Tx) error {
		// A deletion that removed the account first leaves nothing to suspend.
		deactivated, err := tx.ExecContext(ctx, `UPDATE users SET active = FALSE, updated_at = NOW() WHERE id = $1`, suspension.UserID)
		if err != nil {
			return fmt.Errorf("deactivate: %w", err)
		}
		if n, err := deactivated.RowsAffected(); err != nil || n == 0 {
			return errors.Join(adminconsole.ErrUserNotFound, err)
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO abuse_suspensions (user_id, email, reason, reason_code, suspended_at, delete_orgs) VALUES ($1, $2, $3, $4, $5, array_remove(ARRAY[$6::text], ''))
			ON CONFLICT (user_id) DO UPDATE SET email = EXCLUDED.email, reason = EXCLUDED.reason, reason_code = EXCLUDED.reason_code, suspended_at = EXCLUDED.suspended_at,
				delete_orgs = array_remove(abuse_suspensions.delete_orgs, $6) || EXCLUDED.delete_orgs`,
			suspension.UserID, suspension.Email, suspension.Reason, string(suspension.Code), suspension.At, suspension.DeleteOrg); err != nil {
			return fmt.Errorf("record suspension: %w", err)
		}
		if err := noteAccountWorkTx(ctx, tx, storage.DueAccountClose, suspension.UserID, adminconsole.FinishQuiet); err != nil {
			return err
		}
		if err := startOver(ctx, tx, suspension.UserID); err != nil {
			return err
		}
		return recordSuspendedApps(ctx, tx, suspension.UserID, apps)
	})
}

// OrgDeletesOrdered lists the organisations staff ordered deleted and that are still there, the oldest order first. The
// order is part of the suspension's row, so whoever releases the owner, an older server too, takes it back.
func (a *AdminConsole) OrgDeletesOrdered(ctx context.Context) ([]string, error) {
	var ids []string
	err := a.db.QueryRowContext(ctx, `SELECT COALESCE(array_agg(o.id ORDER BY s.suspended_at, o.id), '{}')
		FROM abuse_suspensions s JOIN orgs o ON o.owner_id = s.user_id AND o.id = ANY(s.delete_orgs)`).Scan(pq.Array(&ids))
	return ids, err
}

// OrgDeletesOpen lists those of them that were ordered longer ago than longerThan.
func (a *AdminConsole) OrgDeletesOpen(ctx context.Context, longerThan time.Duration) ([]string, error) {
	var ids []string
	err := a.db.QueryRowContext(ctx, `SELECT COALESCE(array_agg(o.id ORDER BY s.suspended_at, o.id), '{}')
		FROM abuse_suspensions s JOIN orgs o ON o.owner_id = s.user_id AND o.id = ANY(s.delete_orgs)
		WHERE s.suspended_at < now() - make_interval(secs => $1)`, longerThan.Seconds()).Scan(pq.Array(&ids))
	return ids, err
}

// RecordSuspendedApps keeps the apps a suspension is about to stop, with their replicas. On an account released
// meanwhile a running app is not recorded: a row left behind would start it at a later release.
func (a *AdminConsole) RecordSuspendedApps(ctx context.Context, userID string, apps []adminconsole.SuspendedApp) error {
	return a.onAccount(ctx, userID, func(tx *sql.Tx, _ bool) error {
		return recordSuspendedApps(ctx, tx, userID, apps)
	})
}

func recordSuspendedApps(ctx context.Context, tx *sql.Tx, userID string, apps []adminconsole.SuspendedApp) error {
	for _, app := range apps {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO abuse_suspension_apps (user_id, project_id, app_id, app_name, previous_replicas, container_id)
			SELECT $1, $2, $3, $4, $5, a.container_id FROM apps a WHERE a.project_id = $2 AND a.id = $3
				AND (a.status <> 'ACTIVE' OR EXISTS (SELECT 1 FROM abuse_suspensions s WHERE s.user_id = $1))
			ON CONFLICT (user_id, project_id, app_id) DO UPDATE SET previous_replicas = EXCLUDED.previous_replicas, app_name = EXCLUDED.app_name`,
			userID, app.ProjectID, app.AppID, app.AppName, app.PreviousReplicas); err != nil {
			return fmt.Errorf("record app: %w", err)
		}
	}
	return nil
}

// ClaimMail settles the suspension mail for the one caller that finds it
// unsettled; a concurrent caller gets false.
func (a *AdminConsole) ClaimMail(ctx context.Context, userID string) (bool, error) {
	result, err := a.db.ExecContext(ctx, `UPDATE abuse_suspensions SET mail_sent_at = NOW() WHERE user_id = $1 AND mail_sent_at IS NULL`, userID)
	if err != nil {
		return false, err
	}
	claimed, err := result.RowsAffected()
	return claimed == 1, err
}

// ReleaseMail makes the mail owed again after a send that failed.
func (a *AdminConsole) ReleaseMail(ctx context.Context, userID string) error {
	_, err := a.db.ExecContext(ctx, `UPDATE abuse_suspensions SET mail_sent_at = NULL WHERE user_id = $1`, userID)
	return err
}

// ClaimClosureMail records that the closure mail of this org is being sent; a
// second caller gets false. A claim that was never finished (a crash mid-send)
// is taken over after five minutes. The row outlives an unsuspend: an org is
// closed once.
func (a *AdminConsole) ClaimClosureMail(ctx context.Context, userID, orgID string) (bool, error) {
	result, err := a.db.ExecContext(ctx, `
		INSERT INTO abuse_org_closures (user_id, org_id) VALUES ($1, $2)
		ON CONFLICT (user_id, org_id) DO UPDATE SET claimed_at = NOW()
		WHERE abuse_org_closures.sent_at IS NULL AND abuse_org_closures.claimed_at < NOW() - INTERVAL '5 minutes'`, userID, orgID)
	if err != nil {
		return false, err
	}
	claimed, err := result.RowsAffected()
	return claimed == 1, err
}

// MarkClosureMailSent records that the claimed mail went out.
func (a *AdminConsole) MarkClosureMailSent(ctx context.Context, userID, orgID string) error {
	_, err := a.db.ExecContext(ctx, `UPDATE abuse_org_closures SET sent_at = NOW() WHERE user_id = $1 AND org_id = $2`, userID, orgID)
	return err
}

// ClosureMailSent says whether the claimed mail went out.
func (a *AdminConsole) ClosureMailSent(ctx context.Context, userID, orgID string) (bool, error) {
	var sent bool
	err := a.db.QueryRowContext(ctx, `SELECT sent_at IS NOT NULL FROM abuse_org_closures WHERE user_id = $1 AND org_id = $2`, userID, orgID).Scan(&sent)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return sent, err
}

// ReleaseClosureMail makes the closure mail owed again after a send that failed.
func (a *AdminConsole) ReleaseClosureMail(ctx context.Context, userID, orgID string) error {
	_, err := a.db.ExecContext(ctx, `DELETE FROM abuse_org_closures WHERE user_id = $1 AND org_id = $2`, userID, orgID)
	return err
}

// Unsuspend reactivates the account and removes the suspension. The app
// records stay until each app is resumed. An account still queued for
// deletion stays switched off (EXC-989); the row lock comes first, so a
// deletion request that commits meanwhile is seen.
func (a *AdminConsole) Unsuspend(ctx context.Context, userID string) error {
	return a.inTx(ctx, func(tx *sql.Tx) error { return UnsuspendInTx(ctx, tx, userID) })
}

// renewGraceSQL gives a held waiting deletion its grace again, never past the deadline counted from the request.
// A new link is owed, and the old one works until that is recorded. An address already made unreadable cannot be
// mailed, so its holder keeps the first link and is owed none.
const renewGraceSQL = `UPDATE account_deletions d SET due_at = LEAST(now() + make_interval(secs => $2), d.requested_at + make_interval(secs => $3)),
	link_owed = NOT EXISTS (SELECT 1 FROM users u WHERE u.id = d.user_id AND starts_with(u.email, $4))
	WHERE d.user_id = $1 AND d.status = 'pending' AND d.requested_by = 'self' AND NOT d.delete_now AND EXISTS (SELECT 1 FROM abuse_suspensions s WHERE s.user_id = $1)`

// UnsuspendInTx is Unsuspend's writes, for a caller that holds the transaction.
func UnsuspendInTx(ctx context.Context, tx *sql.Tx, userID string) error {
	if _, err := tx.ExecContext(ctx, `SELECT id FROM users WHERE id = $1 FOR UPDATE`, userID); err != nil {
		return fmt.Errorf("lock account: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE users SET active = NOT EXISTS (SELECT 1 FROM account_deletions d WHERE d.user_id = users.id AND d.status = 'pending'), updated_at = NOW() WHERE id = $1`, userID); err != nil {
		return fmt.Errorf("reactivate: %w", err)
	}
	// A waiting deletion gets its full grace again however close the date is, in the same transaction, so no sweep
	// sees the account both unsuspended and due. The sweep mails a new link, and until that mail is accepted nothing is
	// removed and the old link still works (EXC-1134).
	if _, err := tx.ExecContext(ctx, renewGraceSQL, userID, accountdelete.GracePeriod.Seconds(), accountdelete.PersonalDataDeadline.Seconds(), emailhash.Prefix); err != nil {
		return fmt.Errorf("renew the deletion's grace: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM abuse_suspensions WHERE user_id = $1`, userID); err != nil {
		return fmt.Errorf("remove suspension: %w", err)
	}
	if err := startOver(ctx, tx, userID); err != nil {
		return err
	}
	return noteAccountWorkTx(ctx, tx, storage.DueAccountOpen, userID, adminconsole.FinishQuiet)
}

func (a *AdminConsole) SuspendedApps(ctx context.Context, userID string) ([]adminconsole.SuspendedApp, error) {
	rows, err := a.db.QueryContext(ctx, `
		SELECT sa.project_id, sa.app_id, sa.app_name, sa.previous_replicas, COALESCE(di.project_name, pc.name, ''),
			GREATEST(0, EXTRACT(EPOCH FROM sa.start_after - clock_timestamp())), sa.failed_starts, sa.refused_starts
		FROM abuse_suspension_apps sa LEFT JOIN database_instances di ON di.project_id = sa.project_id
		LEFT JOIN projects pc ON pc.id = COALESCE(sa.container_id, di.container_id)
		WHERE sa.user_id = $1 AND sa.start_after IS DISTINCT FROM 'infinity' ORDER BY sa.project_id, sa.app_id`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []adminconsole.SuspendedApp{}
	for rows.Next() {
		var app adminconsole.SuspendedApp
		var rest float64
		if err := rows.Scan(&app.ProjectID, &app.AppID, &app.AppName, &app.PreviousReplicas, &app.ProjectName, &rest, &app.Failed, &app.Refused); err != nil {
			return nil, err
		}
		app.Rest = time.Duration(rest * float64(time.Second))
		out = append(out, app)
	}
	return out, rows.Err()
}

// ForgetSuspendedApp keeps the row while the account is suspended: a suspension made since needs it for its release.
// It keeps it too while the account was noted within SettleAfter: a stop still on its way may close the app again.
func (a *AdminConsole) ForgetSuspendedApp(ctx context.Context, userID, projectID, appID string) error {
	return a.onAccount(ctx, userID, func(tx *sql.Tx, suspended bool) error {
		if suspended {
			return nil
		}
		_, err := tx.ExecContext(ctx, `DELETE FROM abuse_suspension_apps WHERE user_id = $1 AND project_id = $2 AND app_id = $3
			AND NOT EXISTS (SELECT 1 FROM due_work w WHERE w.kind = 'account_open' AND w.project_id = $1 AND w.keep_until > clock_timestamp())`,
			userID, projectID, appID)
		return err
	})
}

// OwnerSuspendedOrgs returns the ids of orgs whose owner is suspended, so a
// project list can say "Suspended" instead of the database's own status.
func (a *AdminConsole) OwnerSuspendedOrgs(ctx context.Context) (map[string]bool, error) {
	rows, err := a.db.QueryContext(ctx, `SELECT o.id FROM orgs o JOIN abuse_suspensions s ON s.user_id = o.owner_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out[id] = true
	}
	return out, rows.Err()
}

// OrgOwnerSuspended says whether one org's owner is suspended: a serving check
// reads the org it needs, not the whole list (EXC-916).
func (a *AdminConsole) OrgOwnerSuspended(ctx context.Context, orgID string) (bool, error) {
	var suspended bool
	err := a.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM orgs o JOIN abuse_suspensions s ON s.user_id = o.owner_id WHERE o.id = $1)`, orgID).Scan(&suspended)
	return suspended, err
}

// SuspendedUsers returns the ids of every abuse-suspended account.
func (a *AdminConsole) SuspendedUsers(ctx context.Context) (map[string]bool, error) {
	rows, err := a.db.QueryContext(ctx, `SELECT user_id FROM abuse_suspensions`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out[id] = true
	}
	return out, rows.Err()
}

func (a *AdminConsole) inTx(ctx context.Context, work func(tx *sql.Tx) error) error {
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	if err := work(tx); err != nil {
		if rbErr := tx.Rollback(); rbErr != nil {
			return errors.Join(err, rbErr)
		}
		return err
	}
	return tx.Commit()
}

// RecordUserLogin stores when and from where the account last signed in, for
// the admin's users table.
func (s *Store) RecordUserLogin(ctx context.Context, userID, ip string, at time.Time) error {
	_, err := s.db.ExecContext(ctx, `UPDATE users SET last_login_at = $2, last_login_ip = $3 WHERE id = $1`, userID, at.UTC(), ip)
	return err
}

// RecentSuspensionChanges names the accounts suspended since the time, from
// the suspension rows, and those unsuspended or suspended since, from the
// audit trail: an unsuspend deletes its suspension row.
func (a *AdminConsole) RecentSuspensionChanges(ctx context.Context, since time.Time) ([]string, error) {
	rows, err := a.db.QueryContext(ctx, `
		SELECT user_id FROM abuse_suspensions WHERE suspended_at >= $1
		UNION
		SELECT resource_id FROM audit_log
		WHERE resource = 'user' AND action IN ($2, $3) AND timestamp >= $1 AND resource_id <> ''
		ORDER BY 1`, since, adminconsole.AuditActionSuspend, adminconsole.AuditActionUnsuspend)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}
