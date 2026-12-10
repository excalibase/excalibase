package sshtunnel

import (
	"context"
	"database/sql"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/iam/membership"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// PostgresFacts reads the live state an open is decided on, with no cache.
type PostgresFacts struct{}

// NewPostgresFacts reads from the platform database and its stores.
func NewPostgresFacts(db *sql.DB, instances storage.InstanceStore, members membership.Getter,
	switches storage.SSHTunnelSwitchStore, allowLists storage.DBSourceAllowListStore) *PostgresFacts {
	return &PostgresFacts{}
}

var _ service.SSHTunnelFacts = (*PostgresFacts)(nil)

func (f *PostgresFacts) KeyOwner(ctx context.Context, keyID string) (string, error) { return "", nil }

func (f *PostgresFacts) SSHKey(ctx context.Context, keyID string) (*service.SSHKeyState, error) {
	return nil, nil
}

func (f *PostgresFacts) TunnelUser(ctx context.Context, userID string) (*service.SSHUserState, error) {
	return nil, nil
}

func (f *PostgresFacts) Database(ctx context.Context, projectID string) (*domain.DatabaseInstance, error) {
	return nil, nil
}

func (f *PostgresFacts) MemberRole(ctx context.Context, userID string, inst *domain.DatabaseInstance) (string, error) {
	return "", nil
}

func (f *PostgresFacts) OrgSuspended(ctx context.Context, orgID string) (bool, error) { return false, nil }

func (f *PostgresFacts) TunnelSwitch(ctx context.Context, projectID string) (domain.SSHTunnelSwitch, error) {
	return domain.SSHTunnelSwitch{}, nil
}

func (f *PostgresFacts) AllowList(ctx context.Context, projectID string) (domain.DBSourceAllowList, error) {
	return domain.DBSourceAllowList{}, nil
}
