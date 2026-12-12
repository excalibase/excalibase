package postgres

import (
	"context"
	"database/sql"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// Every way back into an account that an undo of a change of address takes
// (EXC-988). Each query is one literal: $1 is the account, and where a query
// has more, $2 is when the change was asked for or now, as its args say.
// A key the account made for a service account lets that account make keys of
// its own, for itself or another account; the makers chain follows them all.
const (
	endAllTokensSQL              = `DELETE FROM access_tokens WHERE user_id = $1`
	revokeAccountSSHKeysSQL      = `UPDATE ssh_keys SET revoked_at = $2 WHERE user_id = $1 AND revoked_at IS NULL`
	dropPendingSSHKeysSQL        = `DELETE FROM ssh_key_pending WHERE user_id = $1`
	dropSSHKeyChallengesSQL      = `DELETE FROM ssh_key_challenges WHERE user_id = $1`
	revokeMadeServiceAccountKeys = `WITH RECURSIVE makers(actor) AS (SELECT $1::text UNION SELECT 'service-account:' || k.service_account_id FROM service_account_keys k JOIN makers m ON k.created_by = m.actor) UPDATE service_account_keys SET status = 'revoked', revoked_at = $2 WHERE created_by IN (SELECT actor FROM makers) AND status = 'active'`
	dropMadeStorageKeysSQL       = `WITH RECURSIVE makers(actor) AS (SELECT $1::text UNION SELECT 'service-account:' || k.service_account_id FROM service_account_keys k JOIN makers m ON k.created_by = m.actor) DELETE FROM storage_s3_keys WHERE created_by IN (SELECT actor FROM makers)`
	dropMadeDeployTokensSQL      = `WITH RECURSIVE makers(actor) AS (SELECT $1::text UNION SELECT 'service-account:' || k.service_account_id FROM service_account_keys k JOIN makers m ON k.created_by = m.actor) DELETE FROM site_deploy_tokens WHERE created_by IN (SELECT actor FROM makers)`
	dropMadeSDKKeysSQL           = `WITH RECURSIVE makers(actor) AS (SELECT $1::text UNION SELECT 'service-account:' || k.service_account_id FROM service_account_keys k JOIN makers m ON k.created_by = m.actor) DELETE FROM sdk_keys_made WHERE created_by IN (SELECT actor FROM makers) RETURNING project_id, org_slug, key_id, created_by`
	dropRecentPendingInvitesSQL  = `DELETE FROM pending_invites WHERE invited_by = $1 AND created_at >= $2`
	dropRecentEmailInvitesSQL    = `DELETE FROM email_invites WHERE inviter_user_id = $1 AND created_at >= $2 AND consumed_at IS NULL`
	// Runs after the invites are taken, so an accept that was still in flight has either committed or found nothing.
	dropRecentAcceptancesSQL = `DELETE FROM org_invite_acceptances WHERE invited_by = $1 AND invited_at >= $2 RETURNING org_id, user_id`
	dropInvitedMemberSQL     = `DELETE FROM org_members WHERE org_id = $1 AND user_id = $2`
	dropInvitedGrantsSQL     = `DELETE FROM iam_attachments WHERE org_id = $1 AND user_id = $2`
	dropInvitedProjectsSQL   = `DELETE FROM project_members WHERE org_id = $1 AND user_id = $2`
	dropMFAChallengesSQL     = `DELETE FROM studio_mfa_challenges WHERE user_id = $1`
	dropMCPConfirmationsSQL  = `DELETE FROM mcp_confirmations WHERE user_id = $1`
)

const accessTokensTable = "access_tokens"

// revokeScope is the account an undo clears and when its change was asked for.
type revokeScope struct {
	userID   string
	newEmail string
	since    time.Time
	now      time.Time
}

// credentialKind is one kind of credential an account holds or made, and how the undo takes it.
type credentialKind struct {
	tables []string
	take   func(ctx context.Context, tx *sql.Tx, scope revokeScope, undone *domain.StudioEmailRevert) error
}

// userCredentialKinds is every credential the undo takes, in the order it
// takes them. TestEveryTableThatPointsAtAUserIsClassified fails until a new
// table that points at a user is either listed here or named as not a credential.
var userCredentialKinds = []credentialKind{
	{[]string{accessTokensTable}, counted(endAllTokensSQL, userOnly, func(u *domain.StudioEmailRevert) *int { return &u.TokensEnded })},
	{[]string{"ssh_keys"}, counted(revokeAccountSSHKeysSQL, userAndNow, func(u *domain.StudioEmailRevert) *int { return &u.SSHKeysRevoked })},
	{[]string{"ssh_key_pending"}, counted(dropPendingSSHKeysSQL, userOnly, nil)},
	{[]string{"ssh_key_challenges"}, counted(dropSSHKeyChallengesSQL, userOnly, nil)},
	{[]string{"service_account_keys"}, counted(revokeMadeServiceAccountKeys, userAndNow, func(u *domain.StudioEmailRevert) *int { return &u.ServiceAccountKeysRevoked })},
	{[]string{"storage_s3_keys"}, counted(dropMadeStorageKeysSQL, userOnly, func(u *domain.StudioEmailRevert) *int { return &u.StorageKeysRevoked })},
	{[]string{"site_deploy_tokens"}, counted(dropMadeDeployTokensSQL, userOnly, func(u *domain.StudioEmailRevert) *int { return &u.DeployTokensRevoked })},
	{[]string{"sdk_keys_made"}, takeSDKKeys},
	{[]string{"pending_invites"}, counted(dropRecentPendingInvitesSQL, userAndSince, func(u *domain.StudioEmailRevert) *int { return &u.InvitesDropped })},
	{[]string{"email_invites"}, counted(dropRecentEmailInvitesSQL, userAndSince, func(u *domain.StudioEmailRevert) *int { return &u.InvitesDropped })},
	{[]string{"org_invite_acceptances", "org_members", "iam_attachments", "project_members"}, takeInvitedMembers},
	{[]string{"studio_identities"}, takeMovedIdentities},
	{[]string{"studio_mfa", "studio_mfa_recovery_codes"}, takeRecentSecondStep},
	{[]string{"studio_mfa_challenges"}, counted(dropMFAChallengesSQL, userOnly, nil)},
	{[]string{"password_resets", "email_verifications"}, takeMailedLinks},
	{[]string{"mcp_confirmations"}, counted(dropMCPConfirmationsSQL, userOnly, nil)},
}

// revokeUserCredentials takes every credential in userCredentialKinds from the account inside tx.
func revokeUserCredentials(ctx context.Context, tx *sql.Tx, scope revokeScope, undone *domain.StudioEmailRevert) error {
	for _, kind := range userCredentialKinds {
		if err := kind.take(ctx, tx, scope, undone); err != nil {
			return err
		}
	}
	return nil
}

func userOnly(scope revokeScope) []any     { return []any{scope.userID} }
func userAndNow(scope revokeScope) []any   { return []any{scope.userID, scope.now} }
func userAndSince(scope revokeScope) []any { return []any{scope.userID, scope.since} }

// counted runs query and adds the rows it touched to the count field names, when it names one.
func counted(query string, args func(revokeScope) []any, field func(*domain.StudioEmailRevert) *int) func(context.Context, *sql.Tx, revokeScope, *domain.StudioEmailRevert) error {
	return func(ctx context.Context, tx *sql.Tx, scope revokeScope, undone *domain.StudioEmailRevert) error {
		touched, err := execCount(ctx, tx, query, args(scope)...)
		if err != nil || field == nil {
			return err
		}
		*field(undone) += touched
		return nil
	}
}

// takeSDKKeys forgets the account's SDK keys here; the auth service keeps them,
// so the caller revokes each one there once the undo has committed.
func takeSDKKeys(ctx context.Context, tx *sql.Tx, scope revokeScope, undone *domain.StudioEmailRevert) error {
	rows, err := tx.QueryContext(ctx, dropMadeSDKKeysSQL, scope.userID)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var made domain.SDKKeyMade
		if err := rows.Scan(&made.ProjectID, &made.OrgSlug, &made.KeyID, &made.CreatedBy); err != nil {
			return err
		}
		undone.SDKKeys = append(undone.SDKKeys, made)
	}
	return rows.Err()
}

// takeInvitedMembers removes whoever joined through an invite the account sent
// since the change was asked for, with what they hold in that org.
func takeInvitedMembers(ctx context.Context, tx *sql.Tx, scope revokeScope, undone *domain.StudioEmailRevert) error {
	joined, err := invitedMembers(ctx, tx, scope)
	if err != nil {
		return err
	}
	for _, member := range joined {
		removed, err := execCount(ctx, tx, dropInvitedMemberSQL, member.OrgID, member.UserID)
		if err != nil {
			return err
		}
		for _, query := range []string{dropInvitedGrantsSQL, dropInvitedProjectsSQL} {
			if _, err := tx.ExecContext(ctx, query, member.OrgID, member.UserID); err != nil {
				return err
			}
		}
		if err := revokeKeysBeyondMakers(ctx, tx, member.OrgID, []string{member.UserID}); err != nil {
			return err
		}
		undone.MembersRemoved += removed
	}
	return nil
}

func invitedMembers(ctx context.Context, tx *sql.Tx, scope revokeScope) ([]domain.OrgMember, error) {
	rows, err := tx.QueryContext(ctx, dropRecentAcceptancesSQL, scope.userID, scope.since)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var joined []domain.OrgMember
	for rows.Next() {
		var member domain.OrgMember
		if err := rows.Scan(&member.OrgID, &member.UserID); err != nil {
			return nil, err
		}
		joined = append(joined, member)
	}
	return joined, rows.Err()
}

func takeMovedIdentities(ctx context.Context, tx *sql.Tx, scope revokeScope, _ *domain.StudioEmailRevert) error {
	_, err := tx.ExecContext(ctx, unlinkMovedIdentitiesSQL, scope.userID, scope.newEmail)
	return err
}

func takeRecentSecondStep(ctx context.Context, tx *sql.Tx, scope revokeScope, undone *domain.StudioEmailRevert) error {
	removed, err := dropRecentSecondStep(ctx, tx, scope.userID, scope.since)
	undone.SecondStepRemoved = removed
	return err
}

func takeMailedLinks(ctx context.Context, tx *sql.Tx, scope revokeScope, _ *domain.StudioEmailRevert) error {
	return spendAccountLinks(ctx, tx, scope.userID, scope.now)
}
