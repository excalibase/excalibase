package postgres

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// Every way back into an account that an undo of a change of address takes
// (EXC-988). Each query is one literal: $1 is the account, and where a query
// has more, $2 is the cut-off or now, as its args say.
// A key the account made for a service account lets that account make credentials of
// its own, for itself or another account; the makers chain follows those keys, by the account that
// acted (created_by) or the person whose token it signed in with (root_maker). Credentials are taken by
// either column: created_by is who acted, root_maker who started the chain.
const (
	// A token records the person whose session started the chain (credgen.MakerOf) as its root maker.
	// The undo locks first and deletes second: a write in flight that holds a key or a token of the chain commits
	// before the delete takes its snapshot, and a later write waits on the lock and finds its token gone.
	lockChainKeysSQL             = `WITH RECURSIVE makers(actor) AS (SELECT $1::text UNION SELECT 'service-account:' || k.service_account_id FROM service_account_keys k JOIN makers m ON k.created_by = m.actor OR k.root_maker = m.actor) SELECT 1 FROM service_account_keys WHERE 'service-account:' || service_account_id IN (SELECT actor FROM makers) FOR UPDATE`
	lockMadeTokensSQL            = `WITH RECURSIVE makers(actor) AS (SELECT $1::text UNION SELECT 'service-account:' || k.service_account_id FROM service_account_keys k JOIN makers m ON k.created_by = m.actor OR k.root_maker = m.actor) SELECT 1 FROM access_tokens WHERE user_id = $1 OR root_maker IN (SELECT actor FROM makers) FOR UPDATE`
	endAllTokensSQL              = `WITH RECURSIVE makers(actor) AS (SELECT $1::text UNION SELECT 'service-account:' || k.service_account_id FROM service_account_keys k JOIN makers m ON k.created_by = m.actor OR k.root_maker = m.actor) DELETE FROM access_tokens WHERE user_id = $1 OR root_maker IN (SELECT actor FROM makers)`
	revokeAccountSSHKeysSQL      = `UPDATE ssh_keys SET revoked_at = $2 WHERE user_id = $1 AND revoked_at IS NULL`
	dropPendingSSHKeysSQL        = `DELETE FROM ssh_key_pending WHERE user_id = $1`
	dropSSHKeyChallengesSQL      = `DELETE FROM ssh_key_challenges WHERE user_id = $1`
	revokeMadeServiceAccountKeys = `WITH RECURSIVE makers(actor) AS (SELECT $1::text UNION SELECT 'service-account:' || k.service_account_id FROM service_account_keys k JOIN makers m ON k.created_by = m.actor OR k.root_maker = m.actor) UPDATE service_account_keys SET status = 'revoked', revoked_at = $2 WHERE (created_by IN (SELECT actor FROM makers) OR root_maker IN (SELECT actor FROM makers)) AND status = 'active'`
	dropMadeStorageKeysSQL       = `WITH RECURSIVE makers(actor) AS (SELECT $1::text UNION SELECT 'service-account:' || k.service_account_id FROM service_account_keys k JOIN makers m ON k.created_by = m.actor OR k.root_maker = m.actor) DELETE FROM storage_s3_keys WHERE created_by IN (SELECT actor FROM makers) OR root_maker IN (SELECT actor FROM makers)`
	dropMadeDeployTokensSQL      = `WITH RECURSIVE makers(actor) AS (SELECT $1::text UNION SELECT 'service-account:' || k.service_account_id FROM service_account_keys k JOIN makers m ON k.created_by = m.actor OR k.root_maker = m.actor) DELETE FROM site_deploy_tokens WHERE created_by IN (SELECT actor FROM makers) OR root_maker IN (SELECT actor FROM makers)`
	// SDK keys stay on the ledger, pending, until excalibase-auth revokes them: a failed revoke is retried, never lost.
	pendMadeSDKKeysSQL          = `WITH RECURSIVE makers(actor) AS (SELECT $1::text UNION SELECT 'service-account:' || k.service_account_id FROM service_account_keys k JOIN makers m ON k.created_by = m.actor OR k.root_maker = m.actor) UPDATE sdk_keys_made SET revoke_pending_at = $2, revoke_next_at = $3 WHERE (created_by IN (SELECT actor FROM makers) OR root_maker IN (SELECT actor FROM makers)) AND revoke_pending_at IS NULL RETURNING project_id, org_slug, key_id, created_by`
	dropRecentLogDrainsSQL      = `WITH RECURSIVE makers(actor) AS (SELECT $1::text UNION SELECT 'service-account:' || k.service_account_id FROM service_account_keys k JOIN makers m ON k.created_by = m.actor OR k.root_maker = m.actor) DELETE FROM log_drains WHERE (created_by IN (SELECT actor FROM makers) OR root_maker IN (SELECT actor FROM makers)) AND created_at >= $2`
	dropRecentPendingInvitesSQL = `DELETE FROM pending_invites WHERE invited_by = $1 AND created_at >= $2`
	dropRecentEmailInvitesSQL   = `DELETE FROM email_invites WHERE inviter_user_id = $1 AND created_at >= $2 AND consumed_at IS NULL`
	dropMFAChallengesSQL        = `DELETE FROM studio_mfa_challenges WHERE user_id = $1`
	dropMCPConfirmationsSQL     = `DELETE FROM mcp_confirmations WHERE user_id = $1`
)

const (
	accessTokensTable = "access_tokens"
	logDrainsTable    = "log_drains"
)

// revokeScope is the account an undo clears and its cut-off: what the account set up
// since then may be the mover's. The cut-off is the request less the longest a session
// lives, since a session the mover stole before asking was made no earlier.
type revokeScope struct {
	// changeID is the change of address the undo reverts.
	changeID int64
	userID   string
	newEmail string
	since    time.Time
	now      time.Time
	// held is what the undo locked of the orgs it removes members from, before any credential.
	held heldMembers
	// returned are the organizations the account handed over since the cut-off, which the undo gives back.
	returned []handedOverOrg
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
	// A Studio session is an access token with a listing row in studio_sessions, which goes with the token
	// (ON DELETE CASCADE), so one delete ends both and a session needs no statement of its own.
	{[]string{accessTokensTable}, lockMadeCredentials},
	{[]string{accessTokensTable, "studio_sessions"}, counted(endAllTokensSQL, userOnly, func(u *domain.StudioEmailRevert) *int { return &u.TokensEnded })},
	{[]string{"ssh_keys"}, counted(revokeAccountSSHKeysSQL, userAndNow, func(u *domain.StudioEmailRevert) *int { return &u.SSHKeysRevoked })},
	{[]string{"ssh_key_pending"}, counted(dropPendingSSHKeysSQL, userOnly, nil)},
	{[]string{"ssh_key_challenges"}, counted(dropSSHKeyChallengesSQL, userOnly, nil)},
	{[]string{"service_account_keys"}, counted(revokeMadeServiceAccountKeys, userAndNow, func(u *domain.StudioEmailRevert) *int { return &u.ServiceAccountKeysRevoked })},
	{[]string{"storage_s3_keys"}, counted(dropMadeStorageKeysSQL, userOnly, func(u *domain.StudioEmailRevert) *int { return &u.StorageKeysRevoked })},
	{[]string{"site_deploy_tokens"}, counted(dropMadeDeployTokensSQL, userOnly, func(u *domain.StudioEmailRevert) *int { return &u.DeployTokensRevoked })},
	{[]string{"sdk_keys_made"}, takeSDKKeys},
	{[]string{logDrainsTable}, counted(dropRecentLogDrainsSQL, userAndSince, func(u *domain.StudioEmailRevert) *int { return &u.LogDrainsRemoved })},
	{[]string{"pending_invites"}, counted(dropRecentPendingInvitesSQL, userAndSince, func(u *domain.StudioEmailRevert) *int { return &u.InvitesDropped })},
	{[]string{"email_invites"}, counted(dropRecentEmailInvitesSQL, userAndSince, func(u *domain.StudioEmailRevert) *int { return &u.InvitesDropped })},
	// After the invites: an accept holds the inviter's row before it spends its invite, so one in flight
	// has either committed its grant or waits for this commit and finds its invite gone.
	{[]string{"org_ownership_transfers"}, returnOwnership},
	{[]string{"member_grants", "org_members", "iam_attachments", "project_members"}, takeGrants},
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

// takeSDKKeys marks the account's SDK keys pending revoke; the auth service keeps
// them, so the caller revokes each one there once the undo has committed.
func takeSDKKeys(ctx context.Context, tx *sql.Tx, scope revokeScope, undone *domain.StudioEmailRevert) error {
	keys, err := pendSDKKeys(ctx, tx, scope.now, pendMadeSDKKeysSQL, scope.userID)
	undone.SDKKeys = append(undone.SDKKeys, keys...)
	return err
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

// maxLockRounds bounds the lock loop below; a chain deeper than this is refused, not left spinning.
const maxLockRounds = 50

// lockMadeCredentials locks the keys of the service accounts in the chain, then the tokens the chain made or holds,
// before any is deleted. Waiting on a token lets a write finish a key the first statement could not see, and a token
// made through that key needs the key, which is in the chain only now, so both statements repeat until neither finds
// a row it did not hold before. Every new row needs a key or token already held, so the chain is finite. A write
// signed in with one of them is either finished by now, and its token is in the next statement's snapshot, or waits
// for the undo and finds that key or token gone.
func lockMadeCredentials(ctx context.Context, tx *sql.Tx, scope revokeScope, _ *domain.StudioEmailRevert) error {
	keys, tokens := -1, -1
	for range maxLockRounds {
		lockedKeys, err := lockRows(ctx, tx, lockChainKeysSQL, scope.userID)
		if err != nil {
			return err
		}
		lockedTokens, err := lockRows(ctx, tx, lockMadeTokensSQL, scope.userID)
		if err != nil {
			return err
		}
		if lockedKeys == keys && lockedTokens == tokens {
			return nil
		}
		keys, tokens = lockedKeys, lockedTokens
	}
	return errors.New("the credential chain did not settle while locking it")
}

// lockRows runs a locking select and returns how many rows it locked.
func lockRows(ctx context.Context, tx *sql.Tx, query, userID string) (int, error) {
	rows, err := tx.QueryContext(ctx, query, userID)
	if err != nil {
		return 0, err
	}
	defer func() { _ = rows.Close() }()
	locked := 0
	for rows.Next() {
		locked++
	}
	return locked, rows.Err()
}
