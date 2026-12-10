package sshtunnel

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/iam/membership"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// Whole literal statements, not built from parts.
const (
	keyStateSQL  = `SELECT id, user_id, fingerprint_sha256, expires_at, revoked_at FROM ssh_keys WHERE id = $1`
	userStateSQL = `SELECT u.id, u.active, u.email_verified_at IS NOT NULL, EXISTS (SELECT 1 FROM abuse_suspensions s WHERE s.user_id = u.id), u.kind = 'service' FROM users u WHERE u.id = $1`
	orgStateSQL  = `SELECT EXISTS (SELECT 1 FROM orgs o JOIN abuse_suspensions s ON s.user_id = o.owner_id WHERE o.id = $1)`
)

// factsTimeout bounds each read, so a slow database refuses an open instead of holding it.
const factsTimeout = 3 * time.Second

// contextFinder is an instance store that can give up with its caller.
type contextFinder interface {
	FindByProjectIDContext(ctx context.Context, projectID string) (*domain.DatabaseInstance, error)
}

// PostgresFacts reads the live state an open is decided on, with no cache: a
// revoke, a role change or a suspension applies to the next open. Membership
// is read for the key's user alone, with no token and no platform override.
type PostgresFacts struct {
	db         *sql.DB
	instances  storage.InstanceStore
	members    membership.Getter
	switches   storage.SSHTunnelSwitchStore
	allowLists storage.DBSourceAllowListStore
}

// NewPostgresFacts reads from the platform database and its stores.
func NewPostgresFacts(db *sql.DB, instances storage.InstanceStore, members membership.Getter,
	switches storage.SSHTunnelSwitchStore, allowLists storage.DBSourceAllowListStore) *PostgresFacts {
	return &PostgresFacts{db: db, instances: instances, members: members, switches: switches, allowLists: allowLists}
}

var (
	_ service.SSHTunnelFacts = (*PostgresFacts)(nil)
	_ KeyOwners              = (*PostgresFacts)(nil)
)

// KeyOwner is the user a key was registered by, whatever its state now.
func (f *PostgresFacts) KeyOwner(ctx context.Context, keyID string) (string, error) {
	key, err := f.SSHKey(ctx, keyID)
	if key == nil || err != nil {
		return "", err
	}
	return key.UserID, nil
}

// SSHKey reads one key; nil when there is none.
func (f *PostgresFacts) SSHKey(ctx context.Context, keyID string) (*service.SSHKeyState, error) {
	ctx, cancel := context.WithTimeout(ctx, factsTimeout)
	defer cancel()
	var key service.SSHKeyState
	var expires, revoked sql.NullTime
	err := f.db.QueryRowContext(ctx, keyStateSQL, keyID).Scan(&key.ID, &key.UserID, &key.Fingerprint, &expires, &revoked)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read ssh key: %w", err)
	}
	key.ExpiresAt, key.RevokedAt = timeOrNil(expires), timeOrNil(revoked)
	return &key, nil
}

func timeOrNil(at sql.NullTime) *time.Time {
	if !at.Valid {
		return nil
	}
	return &at.Time
}

// TunnelUser reads the key's user; nil when the account is gone.
func (f *PostgresFacts) TunnelUser(ctx context.Context, userID string) (*service.SSHUserState, error) {
	ctx, cancel := context.WithTimeout(ctx, factsTimeout)
	defer cancel()
	var user service.SSHUserState
	err := f.db.QueryRowContext(ctx, userStateSQL, userID).Scan(&user.ID, &user.Active, &user.EmailVerified, &user.Suspended, &user.Service)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read ssh tunnel user: %w", err)
	}
	return &user, nil
}

// Database reads the database the id names; nil when there is none.
func (f *PostgresFacts) Database(ctx context.Context, projectID string) (*domain.DatabaseInstance, error) {
	ctx, cancel := context.WithTimeout(ctx, factsTimeout)
	defer cancel()
	var inst *domain.DatabaseInstance
	var err error
	if finder, ok := f.instances.(contextFinder); ok {
		inst, err = finder.FindByProjectIDContext(ctx, projectID)
	} else {
		inst, err = f.instances.FindByProjectID(projectID)
	}
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return inst, err
}

// MemberRole is the user's own role in the database's org, "" for none.
func (f *PostgresFacts) MemberRole(ctx context.Context, userID string, inst *domain.DatabaseInstance) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, factsTimeout)
	defer cancel()
	member, err := membership.Of(ctx, f.members, inst.OrgID, userID)
	if membership.IsAbsent(err) || err == nil && member == nil {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return member.Role, nil
}

// OrgSuspended reports whether the org's owner is abuse-suspended, read now.
func (f *PostgresFacts) OrgSuspended(ctx context.Context, orgID string) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, factsTimeout)
	defer cancel()
	var suspended bool
	if err := f.db.QueryRowContext(ctx, orgStateSQL, orgID).Scan(&suspended); err != nil {
		return false, fmt.Errorf("read org suspension: %w", err)
	}
	return suspended, nil
}

// TunnelSwitch is the project's switch; never set reads as off.
func (f *PostgresFacts) TunnelSwitch(ctx context.Context, projectID string) (domain.SSHTunnelSwitch, error) {
	ctx, cancel := context.WithTimeout(ctx, factsTimeout)
	defer cancel()
	state, err := f.switches.GetSSHTunnelSwitch(ctx, projectID)
	if err != nil {
		return domain.SSHTunnelSwitch{}, err
	}
	return state.SSHTunnelSwitch, nil
}

// AllowList is the project's database allow-list.
func (f *PostgresFacts) AllowList(ctx context.Context, projectID string) (domain.DBSourceAllowList, error) {
	ctx, cancel := context.WithTimeout(ctx, factsTimeout)
	defer cancel()
	return f.allowLists.GetDBSourceAllowList(ctx, projectID)
}
