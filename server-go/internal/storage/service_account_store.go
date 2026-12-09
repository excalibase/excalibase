package storage

import (
	"context"
	"errors"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// Refusals of the service account store.
var (
	ErrServiceAccountNotFound  = errors.New("service account not found")
	ErrServiceAccountNameTaken = errors.New("a service account with this name exists in the organization")
	ErrServiceAccountName      = errors.New("a service account name is a lowercase slug of 2 to 40 characters")
	ErrServiceAccountLimit     = errors.New("the organization holds the most service accounts it may")
	ErrServiceAccountDisabled  = errors.New("the service account is disabled")
	ErrServiceAccountKeyLimit  = errors.New("the service account holds the most active keys it may")
	ErrServiceAccountKeyShape  = errors.New("a service account key needs an EXSK key id, a secret digest and a future expiry")
	ErrServiceAccountKeyGone   = errors.New("service account key not found")
)

// Limits of one organisation and one service account.
const (
	MaxServiceAccountsPerOrg       = 25
	MaxActiveKeysPerServiceAccount = 2
)

// ServiceAccountDraft is a new service account. CreatedBy is the person acting, if any.
type ServiceAccountDraft struct {
	OrgID     string
	Name      string
	CreatedBy string
}

// ServiceAccountKeyDraft is a new key. The caller mints the ID and the secret and passes only the digest.
type ServiceAccountKeyDraft struct {
	OrgID            string
	ServiceAccountID string
	Name             string
	KeyID            string
	SecretHash       string
	ExpiresAt        time.Time
	CreatedBy        string
}

// ServiceAccountStore keeps service accounts and their keys. An account lives and dies with its org. At most
// MaxServiceAccountsPerOrg accounts per org and MaxActiveKeysPerServiceAccount active keys per account hold
// under concurrent writes. Every call that names an account also names its org, and an account of another org
// is not found.
type ServiceAccountStore interface {
	CreateServiceAccount(ctx context.Context, draft ServiceAccountDraft) (*domain.ServiceAccount, error)
	ListServiceAccounts(ctx context.Context, orgID string) ([]*domain.ServiceAccount, error)
	DisableServiceAccount(ctx context.Context, orgID, accountID string, at time.Time) error
	DeleteServiceAccount(ctx context.Context, orgID, accountID string) error

	// CreateServiceAccountKey refuses a disabled account and a third active key.
	CreateServiceAccountKey(ctx context.Context, draft ServiceAccountKeyDraft) (*domain.ServiceAccountKey, error)
	ListServiceAccountKeys(ctx context.Context, orgID, accountID string) ([]*domain.ServiceAccountKey, error)
	// RevokeServiceAccountKey keeps the row; revoking twice is not an error.
	RevokeServiceAccountKey(ctx context.Context, orgID, accountID, keyID string, at time.Time) error
	// FindServiceAccountKeyByID returns the key, revoked or not, with the standing of its account and org,
	// or nil.
	FindServiceAccountKeyByID(ctx context.Context, keyID string) (*domain.ServiceAccountKey, error)
	TouchServiceAccountKeyLastUsed(ctx context.Context, keyID string, at time.Time) error
}
