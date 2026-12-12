package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"sort"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// Every membership, role and attachment someone gives is recorded in member_grants in the transaction
// that gives it, with who gave it and when, so an undo of the giver's change of address takes it back
// (EXC-988). TestEveryGrantWriteIsRecorded fails on a new grant write that is not named as recorded.
const (
	grantOrgMember     = "org_member"
	grantOrgAccess     = "org_access"
	grantProjectMember = "project_member"
	grantProjectRole   = "project_role"

	recordGrantSQL = `INSERT INTO member_grants (org_id, user_id, kind, project_id, previous, granted_by, granted_at) VALUES ($1, $2, $3, NULLIF($4, ''), $5::jsonb, $6, $7)`
	// The account's own grants and those of every service account it keyed, since the cut-off; what it gave itself stays.
	takeGrantsSQL             = `WITH RECURSIVE makers(actor) AS (SELECT $1::text UNION SELECT 'service-account:' || k.service_account_id FROM service_account_keys k JOIN makers m ON k.created_by = m.actor) DELETE FROM member_grants WHERE granted_by IN (SELECT actor FROM makers) AND granted_at >= $2 AND user_id <> $1 RETURNING id, org_id, user_id, kind, COALESCE(project_id, ''), COALESCE(previous::text, ''), granted_at`
	dropGrantedMemberSQL      = `DELETE FROM org_members WHERE org_id = $1 AND user_id = $2`
	dropGrantedAttachmentsSQL = `DELETE FROM iam_attachments WHERE org_id = $1 AND user_id = $2`
	dropGrantedProjectsSQL    = `DELETE FROM project_members WHERE org_id = $1 AND user_id = $2`
	// A project grant names the container when the database has one: its databases share their members.
	dropProjectMemberSQL  = `DELETE FROM project_members m WHERE m.user_id = $2 AND (m.container_id = $1 OR (m.container_id IS NULL AND m.project_id = $1))`
	restoreProjectRoleSQL = `UPDATE project_members m SET role = $3 WHERE m.user_id = $2 AND (m.container_id = $1 OR (m.container_id IS NULL AND m.project_id = $1))`
	// SDK keys a removed member, or a service account they keyed, made in the org go pending revoke.
	pendMemberSDKKeysSQL  = `WITH RECURSIVE makers(actor) AS (SELECT $1::text UNION SELECT 'service-account:' || k.service_account_id FROM service_account_keys k JOIN makers m ON k.created_by = m.actor) UPDATE sdk_keys_made SET revoke_pending_at = $3, revoke_next_at = $4 WHERE created_by IN (SELECT actor FROM makers) AND org_slug = (SELECT slug FROM orgs WHERE id = $2) AND revoke_pending_at IS NULL RETURNING project_id, org_slug, key_id, created_by`
	customPolicyDeniesSQL = `SELECT has_deny FROM iam_policies WHERE id = $1 AND org_id = $2`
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

// takenGrants is what an undo takes back, the earliest grant of each kind to each person first.
type takenGrants struct {
	members      []domain.OrgMember
	access       map[domain.OrgMember][]byte
	projects     []projectGrant
	projectRoles map[projectGrant]string
}

type projectGrant struct{ projectID, userID string }

func loadTakenGrants(ctx context.Context, tx *sql.Tx, scope revokeScope) (takenGrants, error) {
	records, err := takeGrantRecords(ctx, tx, scope)
	if err != nil {
		return takenGrants{}, err
	}
	taken := takenGrants{access: map[domain.OrgMember][]byte{}, projectRoles: map[projectGrant]string{}}
	removed := map[domain.OrgMember]bool{}
	dropped := map[projectGrant]bool{}
	for _, grant := range records {
		if err := taken.add(grant, removed, dropped); err != nil {
			return taken, err
		}
	}
	// A person the undo removes needs nothing put back.
	for person := range removed {
		delete(taken.access, person)
	}
	for project := range dropped {
		delete(taken.projectRoles, project)
	}
	return taken, nil
}

// add files one grant, records oldest first, so the first of each kind to a person wins.
func (taken *takenGrants) add(grant grantRecord, removed map[domain.OrgMember]bool, dropped map[projectGrant]bool) error {
	person := domain.OrgMember{OrgID: grant.orgID, UserID: grant.userID}
	project := projectGrant{projectID: grant.projectID, userID: grant.userID}
	switch grant.kind {
	case grantOrgMember:
		if !removed[person] {
			removed[person] = true
			taken.members = append(taken.members, person)
		}
	case grantOrgAccess:
		if _, seen := taken.access[person]; !seen {
			taken.access[person] = grant.previous
		}
	case grantProjectMember:
		if !dropped[project] {
			dropped[project] = true
			taken.projects = append(taken.projects, project)
		}
	case grantProjectRole:
		return taken.addProjectRole(project, grant.previous)
	}
	return nil
}

func (taken *takenGrants) addProjectRole(project projectGrant, previous []byte) error {
	if _, seen := taken.projectRoles[project]; seen {
		return nil
	}
	var role string
	if err := json.Unmarshal(previous, &role); err != nil {
		return err
	}
	taken.projectRoles[project] = role
	return nil
}

// takeGrantRecords removes the account's grant records since the cut-off and returns them oldest first.
func takeGrantRecords(ctx context.Context, tx *sql.Tx, scope revokeScope) ([]grantRecord, error) {
	rows, err := tx.QueryContext(ctx, takeGrantsSQL, scope.userID, scope.since)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	type numbered struct {
		id int64
		grantRecord
	}
	var records []numbered
	for rows.Next() {
		var record numbered
		var previous string
		if err := rows.Scan(&record.id, &record.orgID, &record.userID, &record.kind, &record.projectID, &previous, &record.at); err != nil {
			return nil, err
		}
		if previous != "" {
			record.previous = []byte(previous)
		}
		records = append(records, record)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	sort.Slice(records, func(i, j int) bool {
		if !records[i].at.Equal(records[j].at) {
			return records[i].at.Before(records[j].at)
		}
		return records[i].id < records[j].id
	})
	ordered := make([]grantRecord, 0, len(records))
	for _, record := range records {
		ordered = append(ordered, record.grantRecord)
	}
	return ordered, nil
}

// takeGrants removes the members the account added since the cut-off, with what they hold in that org and
// the SDK keys they made there, puts back the access it changed for members who were there before, and
// does the same for project members and roles. Only people other than the account itself are touched.
func takeGrants(ctx context.Context, tx *sql.Tx, scope revokeScope, undone *domain.StudioEmailRevert) error {
	taken, err := loadTakenGrants(ctx, tx, scope)
	if err != nil {
		return err
	}
	for _, member := range taken.members {
		if err := removeGrantedMember(ctx, tx, member, scope, undone); err != nil {
			return err
		}
	}
	if err := restoreAccess(ctx, tx, taken.access); err != nil {
		return err
	}
	for _, project := range taken.projects {
		if _, err := tx.ExecContext(ctx, dropProjectMemberSQL, project.projectID, project.userID); err != nil {
			return err
		}
	}
	for project, role := range taken.projectRoles {
		if _, err := tx.ExecContext(ctx, restoreProjectRoleSQL, project.projectID, project.userID, role); err != nil {
			return err
		}
	}
	return nil
}

func removeGrantedMember(ctx context.Context, tx *sql.Tx, member domain.OrgMember, scope revokeScope, undone *domain.StudioEmailRevert) error {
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

// restoreAccess puts back, person by person in key order, what each held before the account's first change.
// A person who holds nothing any more was removed since, and stays removed.
func restoreAccess(ctx context.Context, tx *sql.Tx, previous map[domain.OrgMember][]byte) error {
	people := make([]domain.OrgMember, 0, len(previous))
	for person := range previous {
		people = append(people, person)
	}
	sort.Slice(people, func(i, j int) bool {
		if people[i].OrgID != people[j].OrgID {
			return people[i].OrgID < people[j].OrgID
		}
		return people[i].UserID < people[j].UserID
	})
	for _, person := range people {
		if err := restorePersonAccess(ctx, tx, person, previous[person]); err != nil {
			return err
		}
	}
	return nil
}

func restorePersonAccess(ctx context.Context, tx *sql.Tx, person domain.OrgMember, snapshot []byte) error {
	who := storage.MemberChange{OrgID: person.OrgID, ActorID: person.UserID, UserID: person.UserID}
	locked, err := lockForChange(ctx, tx, changeScope{orgID: who.OrgID, actorID: who.ActorID, targetID: who.UserID, orgLockSQL: lockOrgSQL})
	if errors.Is(err, storage.ErrOrgNotFound) || errors.Is(err, storage.ErrUserNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	have, err := loadHeld(ctx, tx, who, locked.roles[who.UserID])
	if err != nil || !have.access.holdsAnything() {
		return err
	}
	want, err := accessOfSnapshot(ctx, tx, who.OrgID, snapshot)
	if err != nil {
		return err
	}
	if err := writeAccess(ctx, tx, who, have, want); err != nil {
		return err
	}
	return revokeKeysBeyondMakers(ctx, tx, who.OrgID, []string{who.UserID})
}

// accessOfSnapshot turns a kept snapshot back into access; a custom policy deleted since is left out.
func accessOfSnapshot(ctx context.Context, tx *sql.Tx, orgID string, encoded []byte) (access, error) {
	var snapshot heldSnapshot
	if err := json.Unmarshal(encoded, &snapshot); err != nil {
		return access{}, err
	}
	restored := access{role: snapshot.Role, grants: map[grantKey]bool{}}
	for _, grant := range snapshot.Grants {
		key := grantKey{managed: grant.Managed, custom: grant.Custom, scope: grant.Scope}
		if key.custom == "" {
			restored.grants[key] = false
			continue
		}
		var denies bool
		err := tx.QueryRowContext(ctx, customPolicyDeniesSQL, key.custom, orgID).Scan(&denies)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return access{}, err
		}
		restored.grants[key] = denies
	}
	return restored, nil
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
