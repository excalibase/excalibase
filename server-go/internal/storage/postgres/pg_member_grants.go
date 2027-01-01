package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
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
	// else added them again since; what it gave itself stays. Each comes once, with the last time it was added.
	addedMembersSQL           = `WITH RECURSIVE makers(actor) AS (SELECT $1::text UNION SELECT 'service-account:' || k.service_account_id FROM service_account_keys k JOIN makers m ON k.created_by = m.actor) SELECT g.org_id, g.user_id, max(g.granted_at) FROM member_grants g WHERE g.kind = 'org_member' AND g.granted_by IN (SELECT actor FROM makers) AND g.granted_at >= $2 AND g.user_id <> $1 AND NOT EXISTS (SELECT 1 FROM member_grants later WHERE later.org_id = g.org_id AND later.user_id = g.user_id AND later.kind = 'org_member' AND later.granted_at > g.granted_at AND later.granted_by NOT IN (SELECT actor FROM makers)) GROUP BY g.org_id, g.user_id ORDER BY g.org_id, g.user_id`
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

// holdActorIn is holdActor for a write that locks the actor's organization too. A deletion of an account locks the
// organizations it owns and then the account, so the accountable owner's organization comes before their row. For
// anyone else ownersOrgSQL matches nothing and their row stays first: an undo of a change of address locks the
// account before the organizations it gives back. What it finds decides nothing.
func holdActorIn(ctx context.Context, tx *sql.Tx, orgID, actorID, ownersOrgSQL string) error {
	if _, err := tx.ExecContext(ctx, ownersOrgSQL, orgID, actorID); err != nil {
		return fmt.Errorf("hold the owner's organization: %w", err)
	}
	return holdActor(ctx, tx, actorID)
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

// addedMember is a member the account added since the cut-off, and when it last added them.
type addedMember struct {
	orgID, userID string
	at            time.Time
}

func addedMembers(ctx context.Context, tx *sql.Tx, scope revokeScope) ([]addedMember, error) {
	rows, err := tx.QueryContext(ctx, addedMembersSQL, scope.userID, scope.since)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var added []addedMember
	for rows.Next() {
		var member addedMember
		if err := rows.Scan(&member.orgID, &member.userID, &member.at); err != nil {
			return nil, err
		}
		added = append(added, member)
	}
	return added, rows.Err()
}

// heldOrg is an org whose owners' and added members' rows the undo holds: their roles as locked, and each
// added person whose locks it holds, with a member row or without one.
type heldOrg struct {
	roles  map[string]string
	locked map[string]bool
}

// heldMembers is what the undo holds of each org it removes members from, by org id.
type heldMembers map[string]*heldOrg

// lockAddedMembers takes the locks of every member the account added before the undo takes any credential, in
// the order of every membership write: org by org, in id order, each person's advisory lock, then the owners'
// and the added members' rows in one statement. Keys come after, as in a write that revokes them.
func lockAddedMembers(ctx context.Context, tx *sql.Tx, scope revokeScope) (heldMembers, error) {
	added, err := addedMembers(ctx, tx, scope)
	if err != nil {
		return nil, err
	}
	held := heldMembers{}
	return held, held.lock(ctx, tx, withReturnedOwner(added, scope.returned, scope.userID))
}

// lock takes the locks of the added members it does not hold yet, an org at a time.
func (held heldMembers) lock(ctx context.Context, tx *sql.Tx, added []addedMember) error {
	for _, run := range byOrg(added) {
		if err := held.lockOrg(ctx, tx, run); err != nil {
			return err
		}
	}
	return nil
}

func (held heldMembers) lockOrg(ctx context.Context, tx *sql.Tx, members []addedMember) error {
	orgID := members[0].orgID
	org := held[orgID]
	if org == nil {
		org = &heldOrg{roles: map[string]string{}, locked: map[string]bool{}}
		held[orgID] = org
	}
	var people []string
	for _, member := range members {
		if !org.locked[member.userID] {
			people = append(people, member.userID)
		}
	}
	if len(people) == 0 {
		return nil
	}
	if err := lockPeople(ctx, tx, orgID, people); err != nil {
		return err
	}
	roles, err := lockOwnersAndMember(ctx, tx, storage.MemberChange{OrgID: orgID, UserID: people[0]}, people[1:]...)
	if err != nil {
		return err
	}
	for id, role := range roles {
		org.roles[id] = role
	}
	for _, id := range people {
		org.locked[id] = true
	}
	return nil
}

// byOrg splits members, ordered by org, into one run per org.
func byOrg(members []addedMember) [][]addedMember {
	var runs [][]addedMember
	for i, member := range members {
		if i == 0 || member.orgID != members[i-1].orgID {
			runs = append(runs, nil)
		}
		runs[len(runs)-1] = append(runs[len(runs)-1], member)
	}
	return runs
}

// takeGrants removes the members the account added since the cut-off, with what they hold in that org and
// the SDK keys they made there, whether they hold a member row or attachments only; it rolls back no other
// change. A member who is the org's last owner stays, and the undo lists them as kept.
func takeGrants(ctx context.Context, tx *sql.Tx, scope revokeScope, undone *domain.StudioEmailRevert) error {
	// Read again now the keys are revoked, so a service account's write that was in flight has committed;
	// a member it added, if any, is locked here, after the keys.
	added, err := addedMembers(ctx, tx, scope)
	if err != nil {
		return err
	}
	if err := scope.held.lock(ctx, tx, added); err != nil {
		return err
	}
	for _, member := range added {
		if err := removeGrantedMember(ctx, tx, member, scope, undone); err != nil {
			return err
		}
	}
	return nil
}

func removeGrantedMember(ctx context.Context, tx *sql.Tx, member addedMember, scope revokeScope, undone *domain.StudioEmailRevert) error {
	org := scope.held[member.orgID]
	// Judged as the member leaving the org: its last owner stays. No accountable owner is named: ownership
	// the account handed on since the cut-off is already back with it (returnOwnership).
	leaving := storage.MemberChange{OrgID: member.orgID, ActorID: member.userID, UserID: member.userID}
	refused := storage.MemberChangeRefusal(org.roles, leaving, "", "")
	if errors.Is(refused, storage.ErrLastOwner) {
		return recordKeptMember(ctx, tx, scope.changeID, member)
	}
	if refused != nil && !errors.Is(refused, storage.ErrOrgMemberNotFound) {
		return refused
	}
	took := 0
	for _, query := range []string{dropGrantedMemberSQL, dropGrantedAttachmentsSQL, dropGrantedProjectsSQL} {
		dropped, err := execCount(ctx, tx, query, member.orgID, member.userID)
		if err != nil {
			return err
		}
		took += dropped
	}
	org.roles = withoutPerson(org.roles, member.userID)
	if err := revokeKeysBeyondMakers(ctx, tx, member.orgID, []string{member.userID}); err != nil {
		return err
	}
	if took > 0 {
		undone.MembersRemoved++
	}
	keys, err := pendSDKKeys(ctx, tx, scope.now, pendMemberSDKKeysSQL, member.userID, member.orgID)
	undone.SDKKeys = append(undone.SDKKeys, keys...)
	return err
}

func withoutPerson(roles map[string]string, userID string) map[string]string {
	left := make(map[string]string, len(roles))
	for id, role := range roles {
		if id != userID {
			left[id] = role
		}
	}
	return left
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
