package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"sort"
	"time"

	"github.com/excalibase/provisioning-poc/internal/credgen"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// Every membership, role and attachment someone gives or changes is recorded in member_grants in the
// transaction that makes it, with who did it and when (EXC-988). An undo of that person's change of
// address removes the members they added since the cut-off and lists the rest for the owner to review;
// it rolls nothing else back. TestEveryGrantWriteIsRecorded fails on a new grant write not named as recorded.
const (
	grantOrgMember     = "org_member"
	grantOrgAccess     = "org_access"
	grantProjectMember = "project_member"
	grantProjectRole   = "project_role"

	recordGrantSQL  = `INSERT INTO member_grants (org_id, user_id, kind, project_id, previous, granted_by, granted_at) VALUES ($1, $2, $3, NULLIF($4, ''), $5::jsonb, $6, $7)`
	recordChangeSQL = `INSERT INTO access_changes_made (org_id, kind, subject_id, changed_by, changed_at) VALUES ($1, $2, $3, $4, $5)`
	// The members the account, or a service account it keyed, added since the cut-off, unless someone
	// else added them again since; what it gave itself stays.
	addedMembersSQL = `WITH RECURSIVE makers(actor) AS (SELECT $1::text UNION SELECT 'service-account:' || k.service_account_id FROM service_account_keys k JOIN makers m ON k.created_by = m.actor) SELECT DISTINCT g.org_id, g.user_id FROM member_grants g WHERE g.kind = 'org_member' AND g.granted_by IN (SELECT actor FROM makers) AND g.granted_at >= $2 AND g.user_id <> $1 AND NOT EXISTS (SELECT 1 FROM member_grants later WHERE later.org_id = g.org_id AND later.user_id = g.user_id AND later.kind = 'org_member' AND later.granted_at > g.granted_at AND later.granted_by NOT IN (SELECT actor FROM makers)) ORDER BY g.org_id, g.user_id`
	// Every access change the account, or a service account it keyed, made between $2 and $3 that is still
	// in place: members it added that the undo kept, other grants, policy edits and service-account switches.
	listAccessChangesSQL      = `WITH RECURSIVE makers(actor) AS (SELECT $1::text UNION SELECT 'service-account:' || k.service_account_id FROM service_account_keys k JOIN makers m ON k.created_by = m.actor), changes AS (SELECT CASE g.kind WHEN 'org_member' THEN 'member_kept' ELSE g.kind END AS kind, g.org_id, COALESCE(NULLIF(u.email, ''), u.username, g.user_id) AS subject, g.granted_at AS at, g.id FROM member_grants g LEFT JOIN users u ON u.id = g.user_id WHERE g.granted_by IN (SELECT actor FROM makers) AND g.granted_at >= $2 AND g.granted_at <= $3 AND (g.kind <> 'org_member' OR (g.user_id <> $1 AND EXISTS (SELECT 1 FROM org_members om WHERE om.org_id = g.org_id AND om.user_id = g.user_id))) UNION ALL SELECT c.kind, c.org_id, COALESCE(p.name, s.name, c.subject_id), c.changed_at, c.id FROM access_changes_made c LEFT JOIN iam_policies p ON c.kind = 'policy_edit' AND p.id = c.subject_id LEFT JOIN service_accounts s ON c.kind <> 'policy_edit' AND s.id = c.subject_id WHERE c.changed_by IN (SELECT actor FROM makers) AND c.changed_at >= $2 AND c.changed_at <= $3) SELECT c.kind, c.org_id, COALESCE(o.name, ''), c.subject, c.at FROM changes c LEFT JOIN orgs o ON o.id = c.org_id ORDER BY c.at, c.kind, c.id LIMIT 500`
	dropGrantedMemberSQL      = `DELETE FROM org_members WHERE org_id = $1 AND user_id = $2`
	dropGrantedAttachmentsSQL = `DELETE FROM iam_attachments WHERE org_id = $1 AND user_id = $2`
	dropGrantedProjectsSQL    = `DELETE FROM project_members WHERE org_id = $1 AND user_id = $2`
	// SDK keys a removed member, or a service account they keyed, made in the org go pending revoke.
	pendMemberSDKKeysSQL = `WITH RECURSIVE makers(actor) AS (SELECT $1::text UNION SELECT 'service-account:' || k.service_account_id FROM service_account_keys k JOIN makers m ON k.created_by = m.actor) UPDATE sdk_keys_made SET revoke_pending_at = $3, revoke_next_at = $4 WHERE created_by IN (SELECT actor FROM makers) AND org_slug = (SELECT slug FROM orgs WHERE id = $2) AND revoke_pending_at IS NULL RETURNING project_id, org_slug, key_id, created_by`
)

// grantRecord is one grant as member_grants keeps it.
type grantRecord struct {
	orgID, userID, kind string
	// projectID is the container, or the database when it has none, of a project grant.
	projectID string
	// previous is what the person held before an org_access or project_role grant, as JSON.
	previous []byte
	by       string
	at       time.Time
}

// holdActor is the first lock of every write that gives or changes access: it refuses a request that
// authenticated before an undo of the actor's change of address, and an undo in flight waits for a write
// that holds it, so the undo sees what that write recorded.
func holdActor(ctx context.Context, tx *sql.Tx, actorID string) error {
	return credgen.Hold(ctx, tx, actorID)
}

func recordGrant(ctx context.Context, tx *sql.Tx, grant grantRecord) error {
	if grant.by == "" {
		return errors.New("a membership or grant needs who gave it")
	}
	var previous sql.NullString
	if grant.previous != nil {
		previous = sql.NullString{String: string(grant.previous), Valid: true}
	}
	_, err := tx.ExecContext(ctx, recordGrantSQL, grant.orgID, grant.userID, grant.kind, grant.projectID, previous, grant.by, grant.at.UTC())
	return err
}

// heldSnapshot is a person's org access as member_grants keeps it.
type heldSnapshot struct {
	Role   string          `json:"role"`
	Grants []grantSnapshot `json:"grants"`
}

type grantSnapshot struct {
	Managed string `json:"managed,omitempty"`
	Custom  string `json:"custom,omitempty"`
	Scope   string `json:"scope"`
}

func snapshotOf(held access) []byte {
	snapshot := heldSnapshot{Role: held.role, Grants: []grantSnapshot{}}
	for key := range held.grants {
		snapshot.Grants = append(snapshot.Grants, grantSnapshot{Managed: key.managed, Custom: key.custom, Scope: key.scope})
	}
	sort.Slice(snapshot.Grants, func(i, j int) bool {
		a, b := snapshot.Grants[i], snapshot.Grants[j]
		return a.Managed+"/"+a.Custom+"/"+a.Scope < b.Managed+"/"+b.Custom+"/"+b.Scope
	})
	encoded, _ := json.Marshal(snapshot) // a struct of strings always encodes
	return encoded
}

// recordAccessChange keeps what the person held before an IAM change by the actor.
func recordAccessChange(ctx context.Context, tx *sql.Tx, who storage.MemberChange, before access) error {
	return recordGrant(ctx, tx, grantRecord{orgID: who.OrgID, userID: who.UserID, kind: grantOrgAccess,
		previous: snapshotOf(before), by: who.ActorID, at: time.Now()})
}

// changeMade is a policy edit or service-account switch, kept for an undo's list.
type changeMade struct {
	orgID, kind, subjectID, by string
}

func recordChangeMade(ctx context.Context, tx *sql.Tx, change changeMade) error {
	if change.by == "" {
		return errors.New("an access change needs who made it")
	}
	_, err := tx.ExecContext(ctx, recordChangeSQL, change.orgID, change.kind, change.subjectID, change.by, time.Now().UTC())
	return err
}

// takeGrants removes the members the account added since the cut-off, with what they hold in that org and
// the SDK keys they made there; it rolls back no other change. A member who is the org's last owner stays,
// and the undo's list names them.
func takeGrants(ctx context.Context, tx *sql.Tx, scope revokeScope, undone *domain.StudioEmailRevert) error {
	added, err := addedMembers(ctx, tx, scope)
	if err != nil {
		return err
	}
	for _, member := range added {
		if err := removeGrantedMember(ctx, tx, member, scope, undone); err != nil {
			return err
		}
	}
	return nil
}

func addedMembers(ctx context.Context, tx *sql.Tx, scope revokeScope) ([]domain.OrgMember, error) {
	rows, err := tx.QueryContext(ctx, addedMembersSQL, scope.userID, scope.since)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var added []domain.OrgMember
	for rows.Next() {
		var member domain.OrgMember
		if err := rows.Scan(&member.OrgID, &member.UserID); err != nil {
			return nil, err
		}
		added = append(added, member)
	}
	return added, rows.Err()
}

func removeGrantedMember(ctx context.Context, tx *sql.Tx, member domain.OrgMember, scope revokeScope, undone *domain.StudioEmailRevert) error {
	// Judged as the member leaving the org: gone already, or its last owner, it stays.
	leaving := storage.MemberChange{OrgID: member.OrgID, ActorID: member.UserID, UserID: member.UserID}
	roles, err := lockOwnersAndMember(ctx, tx, leaving)
	if err != nil {
		return err
	}
	if refused := storage.MemberChangeRefusal(roles, leaving, ""); refused != nil {
		if errors.Is(refused, storage.ErrOrgMemberNotFound) || errors.Is(refused, storage.ErrLastOwner) {
			return nil
		}
		return refused
	}
	removed, err := execCount(ctx, tx, dropGrantedMemberSQL, member.OrgID, member.UserID)
	if err != nil {
		return err
	}
	for _, query := range []string{dropGrantedAttachmentsSQL, dropGrantedProjectsSQL} {
		if _, err := tx.ExecContext(ctx, query, member.OrgID, member.UserID); err != nil {
			return err
		}
	}
	if err := revokeKeysBeyondMakers(ctx, tx, member.OrgID, []string{member.UserID}); err != nil {
		return err
	}
	undone.MembersRemoved += removed
	keys, err := pendSDKKeys(ctx, tx, scope.now, pendMemberSDKKeysSQL, member.UserID, member.OrgID)
	undone.SDKKeys = append(undone.SDKKeys, keys...)
	return err
}

// listAccessChanges lists, oldest first, the access changes the account made between since and until
// that are still in place.
func listAccessChanges(ctx context.Context, db querier, userID string, since, until time.Time) ([]domain.AccessChangeListed, error) {
	rows, err := db.QueryContext(ctx, listAccessChangesSQL, userID, since.UTC(), until.UTC())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	changes := []domain.AccessChangeListed{}
	for rows.Next() {
		var change domain.AccessChangeListed
		if err := rows.Scan(&change.Kind, &change.OrgID, &change.OrgName, &change.Subject, &change.At); err != nil {
			return nil, err
		}
		change.At = change.At.UTC()
		changes = append(changes, change)
	}
	return changes, rows.Err()
}

// pendSDKKeys marks SDK keys pending revoke, leased to the undo for SDKKeyRevokeLease, and returns them.
func pendSDKKeys(ctx context.Context, tx *sql.Tx, now time.Time, query string, args ...any) ([]domain.SDKKeyMade, error) {
	rows, err := tx.QueryContext(ctx, query, append(args, now, now.Add(domain.SDKKeyRevokeLease))...)
	if err != nil {
		return nil, err
	}
	return scanSDKKeys(rows)
}

func scanSDKKeys(rows *sql.Rows) ([]domain.SDKKeyMade, error) {
	defer rows.Close()
	var keys []domain.SDKKeyMade
	for rows.Next() {
		var made domain.SDKKeyMade
		if err := rows.Scan(&made.ProjectID, &made.OrgSlug, &made.KeyID, &made.CreatedBy); err != nil {
			return nil, err
		}
		keys = append(keys, made)
	}
	return keys, rows.Err()
}
