package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/excalibase/provisioning-poc/internal/authz"
	"github.com/excalibase/provisioning-poc/internal/credgen"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/iam/membership"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/lib/pq"
)

func (s *Store) CreateOrg(ctx context.Context, org *domain.Org) error {
	now := time.Now().UTC()
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO orgs (id, name, slug, tier, owner_id, created_at, updated_at)
		 VALUES ($1, $2, $3, $4, $5, $6, $7)`,
		org.ID, org.Name, org.Slug, org.Tier, org.OwnerID, now, now)
	return err
}

func (s *Store) FindOrgByID(ctx context.Context, id string) (*domain.Org, error) {
	return s.scanOrg(s.db.QueryRowContext(ctx,
		`SELECT id, name, slug, tier, owner_id, created_at, updated_at FROM orgs WHERE id = $1`, id))
}

func (s *Store) FindOrgBySlug(ctx context.Context, slug string) (*domain.Org, error) {
	return s.scanOrg(s.db.QueryRowContext(ctx,
		`SELECT id, name, slug, tier, owner_id, created_at, updated_at FROM orgs WHERE slug = $1`, slug))
}

func (s *Store) FindOrgsByUser(ctx context.Context, userID string) ([]*domain.Org, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT o.id, o.name, o.slug, o.tier, o.owner_id, o.created_at, o.updated_at, m.role
		 FROM orgs o JOIN org_members m ON o.id = m.org_id
		 WHERE m.user_id = $1`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var orgs []*domain.Org
	var role string
	for rows.Next() {
		org, err := s.scanOrgRow(rows, &role)
		if err != nil {
			return nil, err
		}
		org.Role = role
		orgs = append(orgs, org)
	}
	return orgs, rows.Err()
}

// FindOrgsByAttachment lists the orgs where the user holds an attachment, once each, with no role: the member
// rows are not asked, so a person who holds policies only is found as well.
func (s *Store) FindOrgsByAttachment(ctx context.Context, userID string) ([]*domain.Org, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT o.id, o.name, o.slug, o.tier, o.owner_id, o.created_at, o.updated_at
		 FROM orgs o WHERE EXISTS (SELECT 1 FROM iam_attachments a WHERE a.org_id = o.id AND a.user_id = $1)
		 ORDER BY o.id`, userID)
	if err != nil {
		return nil, fmt.Errorf("list the orgs of the attachments: %w", err)
	}
	defer rows.Close()
	var orgs []*domain.Org
	for rows.Next() {
		org, err := s.scanOrgRow(rows)
		if err != nil {
			return nil, err
		}
		orgs = append(orgs, org)
	}
	return orgs, rows.Err()
}

func (s *Store) FindAllOrgs(ctx context.Context) ([]*domain.Org, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, name, slug, tier, owner_id, created_at, updated_at FROM orgs`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var orgs []*domain.Org
	for rows.Next() {
		org, err := s.scanOrgRow(rows)
		if err != nil {
			return nil, err
		}
		orgs = append(orgs, org)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return orgs, nil
}

func (s *Store) UpdateOrg(ctx context.Context, org *domain.Org) error {
	now := time.Now().UTC()
	_, err := s.db.ExecContext(ctx,
		`UPDATE orgs SET name = $1, slug = $2, tier = $3, updated_at = $4 WHERE id = $5`,
		org.Name, org.Slug, org.Tier, now, org.ID)
	return err
}

// DeleteOrg: see storage.OrgStore. A deleted free org is recorded on its
// owner, so the free allowance is not handed back.
func (s *Store) DeleteOrg(ctx context.Context, id string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin org delete: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	// The lock project creation takes: a create that began first finishes, and
	// one that begins after sees the org gone.
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock($1, hashtext($2))`,
		orgProjectLimitLockSpace, id); err != nil {
		return fmt.Errorf("lock org project slots: %w", err)
	}
	var ownerID, tier string
	err = tx.QueryRowContext(ctx, `DELETE FROM orgs WHERE id = $1 RETURNING owner_id, tier`, id).Scan(&ownerID, &tier)
	var pqErr *pq.Error
	switch {
	case errors.As(err, &pqErr) && string(pqErr.Code) == foreignKeyViolation:
		return storage.ErrOrgHasProjects
	case errors.Is(err, sql.ErrNoRows):
		return nil
	case err != nil:
		return err
	}
	if strings.EqualFold(tier, string(domain.Free)) {
		if _, err := tx.ExecContext(ctx,
			`UPDATE users SET free_orgs_deleted = free_orgs_deleted + 1 WHERE id = $1`, ownerID); err != nil {
			return fmt.Errorf("record deleted free org: %w", err)
		}
	}
	return tx.Commit()
}

// --- Org Members ---

// AddOrgMember adds the member and records who added them, in one transaction. The right to invite is asked
// in it, as for an invite; a person who adds themself is how an organization is first filled.
func (s *Store) AddOrgMember(ctx context.Context, m *domain.OrgMember) error {
	now := time.Now().UTC()
	return s.inTx(ctx, func(tx *sql.Tx) error {
		if err := holdActorIn(ctx, tx, m.OrgID, m.AddedBy, holdOwnersOrgSQL); err != nil {
			return err
		}
		if m.AddedBy != m.UserID {
			if err := holdMemberWrite(ctx, tx, memberWrite{orgID: m.OrgID, actorID: m.AddedBy, userID: m.UserID, needs: authz.IAMInviteMember}); err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO org_members (org_id, user_id, role, created_at) VALUES ($1, $2, $3, $4)`,
			m.OrgID, m.UserID, m.Role, now); err != nil {
			return err
		}
		return recordGrant(ctx, tx, grantRecord{orgID: m.OrgID, userID: m.UserID, kind: grantOrgMember, by: m.AddedBy, at: now})
	})
}

// RemoveOrgMember removes the membership. It refuses to remove the last
// owner, and an owner removed by anyone but an owner.
func (s *Store) RemoveOrgMember(ctx context.Context, member storage.MemberChange) error {
	return s.changeOrgMember(ctx, member, "", func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx,
			`DELETE FROM org_members WHERE org_id = $1 AND user_id = $2`, member.OrgID, member.UserID)
		return err
	})
}

// UpdateOrgMemberRole sets the member's role. It refuses to demote the last
// owner, and an owner changed by anyone but an owner.
func (s *Store) UpdateOrgMemberRole(ctx context.Context, member storage.MemberChange, role string) error {
	return s.changeOrgMember(ctx, member, role, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx,
			`UPDATE org_members SET role = $1 WHERE org_id = $2 AND user_id = $3`, role, member.OrgID, member.UserID)
		return err
	})
}

// recordRoleChange keeps what the member held before a role change or removal, for an undo's list. A removal
// (no new role) of someone who holds a deny is refused unless an Owner makes it.
func recordRoleChange(ctx context.Context, tx *sql.Tx, member storage.MemberChange, roles map[string]string, newRole string) error {
	before, err := loadHeld(ctx, tx, member, roles[member.UserID])
	if err != nil {
		return err
	}
	if newRole == "" && denyNeedsOwner(actorState{rowRole: roles[member.ActorID]}, before.access.bearsDeny()) {
		return storage.ErrDeniedRemoval
	}
	return recordAccessChange(ctx, tx, member, before.access)
}

// changeOrgMember applies change to one membership with the org's owners and
// the member locked in a fixed order, so two concurrent demotions cannot each
// see the other owner and leave the org with none, and an owner demoted
// meanwhile no longer acts as one. newRole "" is a removal. The org row is held
// so a transfer of ownership cannot move the accountable owner under the change.
func (s *Store) changeOrgMember(ctx context.Context, member storage.MemberChange, newRole string, change func(*sql.Tx) error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := holdActorIn(ctx, tx, member.OrgID, member.ActorID, holdOwnersOrgSQL); err != nil {
		return err
	}
	var accountableID string
	if err := tx.QueryRowContext(ctx, lockOrgSQL, member.OrgID).Scan(&accountableID); err != nil {
		return notFoundAs(err, storage.ErrOrgMemberNotFound)
	}
	if err := lockPeople(ctx, tx, member.OrgID, distinctPeople(member.ActorID, member.UserID)); err != nil {
		return err
	}
	roles, err := lockOwnersAndMember(ctx, tx, member)
	if err != nil {
		return err
	}
	// The caller's row is not selected by id: only an owner may act on an
	// owner, and every owner is already locked and read here.
	if err := storage.MemberChangeRefusal(roles, member, newRole, accountableID); err != nil {
		return err
	}
	if err := refuseMemberChangeFrom(ctx, tx, member, newRole); err != nil {
		return err
	}
	if err := recordRoleChange(ctx, tx, member, roles, newRole); err != nil {
		return err
	}
	if err := change(tx); err != nil {
		return err
	}
	if err := revokeKeysBeyondMakers(ctx, tx, member.OrgID, []string{member.UserID}); err != nil {
		return err
	}
	return tx.Commit()
}

// lockOwnersAndMember locks every owner row, the member's row and any named person's row in user id
// order, and returns their roles. Every membership write takes these locks first and in this order.
func lockOwnersAndMember(ctx context.Context, tx *sql.Tx, member storage.MemberChange, alsoLocked ...string) (map[string]string, error) {
	rows, err := tx.QueryContext(ctx,
		`SELECT user_id, role FROM org_members
		 WHERE org_id = $1 AND (role = $2 OR user_id = ANY($3))
		 ORDER BY user_id FOR UPDATE`, member.OrgID, domain.OrgRoleOwner, pq.Array(append([]string{member.UserID}, alsoLocked...)))
	if err != nil {
		return nil, err
	}
	return scanLockedRoles(rows)
}

// scanLockedRoles reads the roles of the memberships a change holds locked:
// every owner and the member, which is all storage.MemberChangeRefusal needs.
func scanLockedRoles(rows *sql.Rows) (map[string]string, error) {
	defer rows.Close()
	roles := map[string]string{}
	for rows.Next() {
		var id, role string
		if err := rows.Scan(&id, &role); err != nil {
			return nil, err
		}
		roles[id] = role
	}
	return roles, rows.Err()
}

func (s *Store) ListOrgMembers(ctx context.Context, orgID string) ([]*domain.OrgMember, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT m.org_id, m.user_id, m.role, m.created_at, u.email, u.username
		 FROM org_members m JOIN users u ON m.user_id = u.id
		 WHERE m.org_id = $1`, orgID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var members []*domain.OrgMember
	for rows.Next() {
		m := &domain.OrgMember{}
		var createdAt sql.NullTime
		if err := rows.Scan(&m.OrgID, &m.UserID, &m.Role, &createdAt, &m.Email, &m.Username); err != nil {
			return nil, err
		}
		if createdAt.Valid {
			m.CreatedAt = &domain.FlexTime{Time: createdAt.Time}
		}
		members = append(members, m)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return members, nil
}

func (s *Store) GetOrgMember(ctx context.Context, orgID, userID string) (*domain.OrgMember, error) {
	m := &domain.OrgMember{}
	var createdAt sql.NullTime
	err := s.db.QueryRowContext(ctx,
		`SELECT m.org_id, m.user_id, m.role, m.created_at, u.email, u.username
		 FROM org_members m JOIN users u ON m.user_id = u.id
		 WHERE m.org_id = $1 AND m.user_id = $2`, orgID, userID,
	).Scan(&m.OrgID, &m.UserID, &m.Role, &createdAt, &m.Email, &m.Username)
	if err != nil {
		return nil, readOrGone("org member", err)
	}
	if createdAt.Valid {
		m.CreatedAt = &domain.FlexTime{Time: createdAt.Time}
	}
	return m, nil
}

// --- Project Members ---

// Members belong to the container, so a database id reaches them through the
// container it is in. A row the previous binary wrote before its container id was
// filled is still found by the project id it carries.
const memberOfProject = `(m.container_id = (SELECT container_id FROM database_instances WHERE project_id = $1)
	OR (m.container_id IS NULL AND m.project_id = $1))`

func (s *Store) AddProjectMember(ctx context.Context, m *domain.ProjectMember) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin add project member: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck // rollback after a commit is a no-op
	if err := holdActorIn(ctx, tx, m.OrgID, m.AddedBy, holdOwnersOrgSQL); err != nil {
		return err
	}
	if err := holdOrg(ctx, tx, m.OrgID); err != nil {
		return err
	}
	containerID, err := holdContainerForNewMember(ctx, tx, m)
	if err != nil {
		return err
	}
	if err := holdMemberWrite(ctx, tx, projectMemberWrite(m.OrgID, m.AddedBy, m.UserID)); err != nil {
		return err
	}
	now := time.Now().UTC()
	_, err = tx.ExecContext(ctx,
		`INSERT INTO project_members (project_id, org_id, user_id, role, created_at, container_id) VALUES ($1, $2, $3, $4, $5, $6)`,
		m.ProjectID, m.OrgID, m.UserID, m.Role, now, containerID)
	var pqErr *pq.Error
	if errors.As(err, &pqErr) {
		switch string(pqErr.Code) {
		case uniqueViolation:
			return storage.ErrProjectMemberExists
		case foreignKeyViolation:
			return storage.ErrUserNotFound
		}
	}
	if err != nil {
		return err
	}
	grant := grantRecord{orgID: m.OrgID, userID: m.UserID, kind: grantProjectMember, projectID: m.ProjectID, by: m.AddedBy, at: now}
	if containerID.Valid {
		grant.projectID = containerID.String
	}
	if err := recordGrant(ctx, tx, grant); err != nil {
		return err
	}
	return tx.Commit()
}

// holdContainerForNewMember locks what the member is added to and refuses one who is already in it.
func holdContainerForNewMember(ctx context.Context, tx *sql.Tx, m *domain.ProjectMember) (sql.NullString, error) {
	var containerID sql.NullString
	// The database row is shared-locked, so it cannot be deleted under the add; then the
	// container row, the lock order a delete takes too.
	err := tx.QueryRowContext(ctx, `SELECT container_id FROM database_instances WHERE project_id = $1 FOR SHARE`, m.ProjectID).Scan(&containerID)
	if errors.Is(err, sql.ErrNoRows) {
		return containerID, storage.ErrProjectNotFound
	}
	if err != nil {
		return containerID, fmt.Errorf("find the container of %s: %w", m.ProjectID, err)
	}
	if !containerID.Valid {
		return containerID, nil
	}
	// One add at a time per container, so two databases cannot both add the same user.
	if _, err := tx.ExecContext(ctx, `SELECT 1 FROM projects WHERE id = $1 FOR UPDATE`, containerID.String); err != nil {
		return containerID, fmt.Errorf("lock the container of %s: %w", m.ProjectID, err)
	}
	var present bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM project_members WHERE container_id = $1 AND user_id = $2)`,
		containerID.String, m.UserID).Scan(&present); err != nil {
		return containerID, fmt.Errorf("look for the member: %w", err)
	}
	if present {
		return containerID, storage.ErrProjectMemberExists
	}
	return containerID, nil
}

// The member's row of a project, its container's when the database has one; memberOfProject spelled out.
const (
	lockProjectMemberSQL = `SELECT m.org_id, COALESCE(m.container_id, m.project_id), m.role FROM project_members m
		WHERE (m.container_id = (SELECT container_id FROM database_instances WHERE project_id = $1) OR (m.container_id IS NULL AND m.project_id = $1))
		AND m.user_id = $2 FOR UPDATE`
	setProjectRoleSQL = `UPDATE project_members m SET role = $3
		WHERE (m.container_id = (SELECT container_id FROM database_instances WHERE project_id = $1) OR (m.container_id IS NULL AND m.project_id = $1))
		AND m.user_id = $2`
)

// UpdateProjectMemberRole sets the member's project role and records the role before, by actorID.
func (s *Store) UpdateProjectMemberRole(ctx context.Context, projectID, userID, role, actorID string) error {
	return s.inTx(ctx, func(tx *sql.Tx) error {
		if err := holdActor(ctx, tx, actorID); err != nil {
			return err
		}
		var orgID, project, before string
		err := tx.QueryRowContext(ctx,
			lockProjectMemberSQL,
			projectID, userID).Scan(&orgID, &project, &before)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx,
			setProjectRoleSQL, projectID, userID, role); err != nil {
			return err
		}
		previous, _ := json.Marshal(before) // a string always encodes
		return recordGrant(ctx, tx, grantRecord{orgID: orgID, userID: userID, kind: grantProjectRole, projectID: project,
			previous: previous, by: actorID, at: time.Now()})
	})
}

func (s *Store) ListProjectMembers(ctx context.Context, projectID string) ([]*domain.ProjectMember, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT m.project_id, m.org_id, m.user_id, m.role, m.created_at, u.email, u.username
		 FROM project_members m JOIN users u ON m.user_id = u.id
		 WHERE `+memberOfProject, projectID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var members []*domain.ProjectMember
	for rows.Next() {
		m := &domain.ProjectMember{}
		var createdAt sql.NullTime
		if err := rows.Scan(&m.ProjectID, &m.OrgID, &m.UserID, &m.Role, &createdAt, &m.Email, &m.Username); err != nil {
			return nil, err
		}
		if createdAt.Valid {
			m.CreatedAt = &domain.FlexTime{Time: createdAt.Time}
		}
		members = append(members, m)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return members, nil
}

func (s *Store) GetProjectMember(ctx context.Context, projectID, userID string) (*domain.ProjectMember, error) {
	m := &domain.ProjectMember{}
	var createdAt sql.NullTime
	err := s.db.QueryRowContext(ctx,
		`SELECT m.project_id, m.org_id, m.user_id, m.role, m.created_at, u.email, u.username
		 FROM project_members m JOIN users u ON m.user_id = u.id
		 WHERE `+memberOfProject+` AND m.user_id = $2`, projectID, userID,
	).Scan(&m.ProjectID, &m.OrgID, &m.UserID, &m.Role, &createdAt, &m.Email, &m.Username)
	if err != nil {
		return nil, readOrGone("project member", err)
	}
	if createdAt.Valid {
		m.CreatedAt = &domain.FlexTime{Time: createdAt.Time}
	}
	return m, nil
}

// --- Pending Invites ---

// RestorePendingInvite files a spent invite again, but never over one that
// exists for the address: an admin's newer invite wins.
// It keeps the time the invite was first sent, and is refused once the
// inviter's credential generation moved on (a new password, or an undone change
// of address) since the invite was accepted.
func (s *Store) RestorePendingInvite(ctx context.Context, invite *domain.PendingInvite) error {
	if invite.TokenHash == "" || invite.ExpiresAt == nil {
		return errors.New("pending invite needs a token hash and an expiry")
	}
	return s.inTx(ctx, func(tx *sql.Tx) error {
		if err := credgen.HoldAt(ctx, tx, invite.InvitedBy, invite.InviterGeneration); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx,
			`INSERT INTO pending_invites (org_id, email, role, invited_by, token_hash, expires_at, created_at)
			 VALUES ($1, $2, $3, $4, $5, $6, COALESCE($7, NOW()))
			 ON CONFLICT (org_id, lower(email)) DO NOTHING`,
			invite.OrgID, invite.Email, invite.Role, invite.InvitedBy, invite.TokenHash, invite.ExpiresAt.Time, flexTimeOrNil(invite.CreatedAt))
		return err
	})
}

// CreatePendingInvite files the invite, replacing any earlier one for the same
// address in the org, in any case: re-inviting issues a new link and the old one stops working.
func (s *Store) CreatePendingInvite(ctx context.Context, invite *domain.PendingInvite) error {
	if invite.TokenHash == "" || invite.ExpiresAt == nil {
		return errors.New("pending invite needs a token hash and an expiry")
	}
	return s.inTx(ctx, func(tx *sql.Tx) error {
		if err := holdActorIn(ctx, tx, invite.OrgID, invite.InvitedBy, holdOwnersOrgSQL); err != nil {
			return err
		}
		if err := refuseInviteFrom(ctx, tx, invite.OrgID, invite.InvitedBy, invite.Role); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx,
			`INSERT INTO pending_invites (org_id, email, role, invited_by, token_hash, expires_at)
			 VALUES ($1, $2, $3, $4, $5, $6)
			 ON CONFLICT (org_id, lower(email)) DO UPDATE SET
			   email = EXCLUDED.email, role = EXCLUDED.role, invited_by = EXCLUDED.invited_by,
			   token_hash = EXCLUDED.token_hash, expires_at = EXCLUDED.expires_at,
			   created_at = NOW()`,
			invite.OrgID, invite.Email, invite.Role, invite.InvitedBy, invite.TokenHash, invite.ExpiresAt.Time)
		return err
	})
}

func flexTimeOrNil(at *domain.FlexTime) any {
	if at == nil {
		return nil
	}
	return at.Time.UTC()
}

// pendingInviteColumns is the select list its scanner reads, in order.
// The queries spell it out as one literal; query_text_test pins them to it.
const pendingInviteColumns = `id, org_id, email, role, invited_by, expires_at, created_at`

const (
	findPendingInviteSQL   = `SELECT id, org_id, email, role, invited_by, expires_at, created_at FROM pending_invites WHERE token_hash = $1 AND expires_at > $2`
	acceptPendingInviteSQL = `DELETE FROM pending_invites WHERE token_hash = $1 AND expires_at > $2 RETURNING id, org_id, email, role, invited_by, expires_at, created_at`
	listPendingInvitesSQL  = `SELECT id, org_id, email, role, invited_by, expires_at, created_at FROM pending_invites WHERE org_id = $1`
)

// rowScanner is the common interface of *sql.Row and *sql.Rows.
type rowScanner interface {
	Scan(dest ...any) error
}

func scanPendingInvite(row rowScanner) (*domain.PendingInvite, error) {
	inv := &domain.PendingInvite{}
	var expiresAt, createdAt sql.NullTime
	if err := row.Scan(&inv.ID, &inv.OrgID, &inv.Email, &inv.Role, &inv.InvitedBy, &expiresAt, &createdAt); err != nil {
		return nil, err
	}
	if expiresAt.Valid {
		inv.ExpiresAt = &domain.FlexTime{Time: expiresAt.Time}
	}
	if createdAt.Valid {
		inv.CreatedAt = &domain.FlexTime{Time: createdAt.Time}
	}
	return inv, nil
}

func (s *Store) FindPendingInviteByToken(ctx context.Context, tokenHash string, now time.Time) (*domain.PendingInvite, error) {
	inv, err := scanPendingInvite(s.db.QueryRowContext(ctx,
		findPendingInviteSQL,
		tokenHash, now))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, storage.ErrInviteInvalid
	}
	return inv, err
}

func (s *Store) AcceptPendingInvite(ctx context.Context, tokenHash, userID string, now time.Time) (*domain.PendingInvite, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	if err := holdForAccept(ctx, tx, tokenHash, userID, now); err != nil {
		return nil, err
	}
	inv, err := scanPendingInvite(tx.QueryRowContext(ctx,
		acceptPendingInviteSQL,
		tokenHash, now))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, storage.ErrInviteInvalid
	}
	if err != nil {
		return nil, err
	}
	if err := refuseHolderOfAttachments(ctx, tx, inv.OrgID, userID); err != nil {
		return nil, err
	}
	// Rolled back with the delete, so it reads as an invite that is no longer good.
	if err := refuseInviteFrom(ctx, tx, inv.OrgID, inv.InvitedBy, inv.Role); isInviteRefusal(err) {
		return nil, storage.ErrInviteInvalid
	} else if err != nil {
		return nil, err
	}
	res, err := tx.ExecContext(ctx,
		`INSERT INTO org_members (org_id, user_id, role, created_at) VALUES ($1, $2, $3, $4)
		 ON CONFLICT DO NOTHING`,
		inv.OrgID, userID, inv.Role, now.UTC())
	if err != nil {
		return nil, err
	}
	if added, err := res.RowsAffected(); err != nil || added == 0 {
		return nil, errors.Join(storage.ErrAlreadyOrgMember, err)
	}
	// Asked of a new person only; the rollback takes the member row back and leaves the invite unspent.
	if err := refuseWhileOwnerDeletes(ctx, tx, inv.OrgID); err != nil {
		return nil, err
	}
	if err := recordInviteAcceptance(ctx, tx, inv, userID, now); err != nil {
		return nil, err
	}
	return inv, tx.Commit()
}

// An accept locks the rows below in the order whoever else wants two of them takes them, before the invite is
// spent. Every step is a share lock, so accepts never wait on each other.
const (
	// The person accepting comes first: the member row's key check locks their account later, and an undo of their
	// own change of address holds it while it waits for the organizations it gives back. Not its accountable owner:
	// that account comes after the organization, below, and is refused as a member already.
	holdAccepterSQL = `SELECT 1 FROM users WHERE id = $1 AND NOT EXISTS (SELECT 1 FROM orgs WHERE id = $2 AND owner_id = $1) FOR SHARE`
	// The organization before its accountable owner, as a deletion request and the day-20 purge lock them. It
	// matches, and locks, nothing when the inviter is somebody else: their row comes first then, as in every write
	// of access and in an undo of their change of address, which gives organizations back after updating it.
	holdOwnersOrgSQL = `SELECT 1 FROM orgs WHERE id = $1 AND owner_id = $2 FOR KEY SHARE`
	holdInviterSQL   = `SELECT 1 FROM users WHERE id = $1 FOR SHARE`
	holdOrgSQL       = `SELECT 1 FROM orgs WHERE id = $1 FOR KEY SHARE`
)

// holdForAccept takes the invite's organization and the two accounts in that order. The organization is held
// when the pending deletion is asked about, and a change of the inviter's address drops the invite first.
func holdForAccept(ctx context.Context, tx *sql.Tx, tokenHash, userID string, now time.Time) error {
	var orgID, inviter string
	err := tx.QueryRowContext(ctx, `SELECT org_id, invited_by FROM pending_invites WHERE token_hash = $1 AND expires_at > $2`, tokenHash, now).Scan(&orgID, &inviter)
	if errors.Is(err, sql.ErrNoRows) {
		return storage.ErrInviteInvalid
	}
	if err != nil {
		return err
	}
	for _, lock := range []struct {
		what, query string
		args        []any
	}{
		{"the person", holdAccepterSQL, []any{userID, orgID}},
		{"the owner's organization", holdOwnersOrgSQL, []any{orgID, inviter}},
		{"the inviter", holdInviterSQL, []any{inviter}},
		{"the organization", holdOrgSQL, []any{orgID}},
	} {
		if _, err := tx.ExecContext(ctx, lock.query, lock.args...); err != nil {
			return fmt.Errorf("hold %s: %w", lock.what, err)
		}
	}
	return nil
}

// refuseWhileOwnerDeletes keeps new people out of an organization whose accountable owner has a pending account
// deletion: the deletion was accepted because nobody else had access. The caller holds the organization's row.
func refuseWhileOwnerDeletes(ctx context.Context, tx *sql.Tx, orgID string) error {
	var pending bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM orgs o JOIN account_deletions d ON d.user_id = o.owner_id
		WHERE o.id = $1 AND d.status = 'pending')`, orgID).Scan(&pending); err != nil {
		return fmt.Errorf("check the owner's deletion: %w", err)
	}
	if pending {
		return storage.ErrOrgTakesNoNewPeople
	}
	return nil
}

// recordInviteAcceptance records the membership as the inviter's grant at the time of the invite, so an
// undo of the inviter's change of address removes it again, and reads the inviter's credential generation
// for a restore.
func recordInviteAcceptance(ctx context.Context, tx *sql.Tx, inv *domain.PendingInvite, userID string, now time.Time) error {
	if err := tx.QueryRowContext(ctx, `SELECT credential_generation FROM users WHERE id = $1`, inv.InvitedBy).Scan(&inv.InviterGeneration); err != nil {
		return fmt.Errorf("read the inviter: %w", err)
	}
	invitedAt := now
	if inv.CreatedAt != nil {
		invitedAt = inv.CreatedAt.Time
	}
	return recordGrant(ctx, tx, grantRecord{orgID: inv.OrgID, userID: userID, kind: grantOrgMember, by: inv.InvitedBy, at: invitedAt})
}

// refuseHolderOfAttachments stops an invite from turning someone who already holds attachments in the org into a
// plain member: the insert of a member row clears what they hold, a deny included. They are a member already, so
// the invite is refused as one and the transaction leaves it unspent. The person's lock is taken first, as every
// change to their attachments does, so a change in flight is seen.
func refuseHolderOfAttachments(ctx context.Context, tx *sql.Tx, orgID, userID string) error {
	if _, err := tx.ExecContext(ctx, lockPersonSQL, iamPersonLockSpace, orgID+"/"+userID); err != nil {
		return err
	}
	var holds bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM iam_attachments WHERE org_id = $1 AND user_id = $2)`,
		orgID, userID).Scan(&holds); err != nil {
		return err
	}
	if holds {
		return storage.ErrAlreadyOrgMember
	}
	return nil
}

func (s *Store) DeletePendingInvite(ctx context.Context, orgID string, id int64) error {
	result, err := s.db.ExecContext(ctx, `DELETE FROM pending_invites WHERE id = $1 AND org_id = $2`, id, orgID)
	if err != nil {
		return err
	}
	gone, err := result.RowsAffected()
	if err == nil && gone == 0 {
		return storage.ErrInviteInvalid
	}
	return err
}

func (s *Store) ListPendingInvites(ctx context.Context, orgID string) ([]*domain.PendingInvite, error) {
	rows, err := s.db.QueryContext(ctx,
		listPendingInvitesSQL, orgID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var invites []*domain.PendingInvite
	for rows.Next() {
		inv, err := scanPendingInvite(rows)
		if err != nil {
			return nil, err
		}
		invites = append(invites, inv)
	}
	return invites, rows.Err()
}

// --- Scan helpers ---

func (s *Store) scanOrg(row *sql.Row) (*domain.Org, error) {
	org := &domain.Org{}
	var createdAt, updatedAt sql.NullTime
	err := row.Scan(&org.ID, &org.Name, &org.Slug, &org.Tier, &org.OwnerID, &createdAt, &updatedAt)
	if err != nil {
		return nil, readOrGone("org", err)
	}
	if createdAt.Valid {
		org.CreatedAt = &domain.FlexTime{Time: createdAt.Time}
	}
	if updatedAt.Valid {
		org.UpdatedAt = &domain.FlexTime{Time: updatedAt.Time}
	}
	return org, nil
}

// scanOrgRow reads an org row; extra receives any columns selected after updated_at.
func (s *Store) scanOrgRow(rows *sql.Rows, extra ...any) (*domain.Org, error) {
	org := &domain.Org{}
	var createdAt, updatedAt sql.NullTime
	dest := append([]any{&org.ID, &org.Name, &org.Slug, &org.Tier, &org.OwnerID, &createdAt, &updatedAt}, extra...)
	err := rows.Scan(dest...)
	if err != nil {
		return nil, err
	}
	if createdAt.Valid {
		org.CreatedAt = &domain.FlexTime{Time: createdAt.Time}
	}
	if updatedAt.Valid {
		org.UpdatedAt = &domain.FlexTime{Time: updatedAt.Time}
	}
	return org, nil
}

var _ membership.AttachedOrgLister = (*Store)(nil)

// readOrGone is the error of a read of one record: "not found" only when the
// database answered that there is none.
func readOrGone(what string, err error) error {
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("%s not found: %w", what, err)
	}
	return storage.ReadFailed(what, err)
}
