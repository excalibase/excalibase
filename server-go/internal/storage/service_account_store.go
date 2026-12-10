package storage

import (
	"context"
	"errors"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// Refusals of the service account store.
var (
	ErrServiceAccountNotFound    = errors.New("service account not found")
	ErrServiceAccountNameTaken   = errors.New("a service account with this name exists in the organization")
	ErrServiceAccountName        = errors.New("a service account name is a lowercase slug of 2 to 40 characters")
	ErrServiceAccountLimit       = errors.New("the organization holds the most service accounts it may")
	ErrServiceAccountDisabled    = errors.New("the service account is disabled")
	ErrServiceAccountKeyLimit    = errors.New("the service account holds the most active keys it may")
	ErrServiceAccountKeyShape    = errors.New("a service account key needs an EXSK key id, a secret digest and a future expiry")
	ErrServiceAccountKeyLifetime = errors.New("a service account key may not outlive the longest lifetime the platform allows")
	ErrServiceAccountKeyGone     = errors.New("service account key not found")
)

// Limits of one organisation and one service account.
const (
	MaxServiceAccountsPerOrg       = 25
	MaxActiveKeysPerServiceAccount = 2
	// MaxServiceAccountKeyLifetime is the longest a key may live from the moment it is created, the longest a
	// personal token may live too (EXC-444 gives no figure for service account keys).
	MaxServiceAccountKeyLifetime = 365 * 24 * time.Hour
)

// CheckServiceAccountKeyExpiry refuses an expiry that is missing, already past, or later than now plus
// MaxServiceAccountKeyLifetime. An expiry exactly at the cap is allowed.
func CheckServiceAccountKeyExpiry(now, expiresAt time.Time) error {
	switch {
	case expiresAt.IsZero() || !expiresAt.After(now):
		return ErrServiceAccountKeyShape
	case expiresAt.After(now.Add(MaxServiceAccountKeyLifetime)):
		return ErrServiceAccountKeyLifetime
	}
	return nil
}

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
	// DisableServiceAccount and EnableServiceAccount judge the acting person inside the transaction, on the
	// right they hold now (iam:UpdateMember), under the locks every IAM write takes in the same order. An
	// actor without it is refused with ErrActorNotAllowed. Disabling twice keeps the first time; enabling an
	// enabled account is not an error.
	DisableServiceAccount(ctx context.Context, orgID, accountID, actorID string, at time.Time) error
	EnableServiceAccount(ctx context.Context, orgID, accountID, actorID string) error
	DeleteServiceAccount(ctx context.Context, orgID, accountID string) error

	// CreateServiceAccountKey, which a rotation also goes through, refuses a disabled account, a third active
	// key and an expiry CheckServiceAccountKeyExpiry refuses.
	CreateServiceAccountKey(ctx context.Context, draft ServiceAccountKeyDraft) (*domain.ServiceAccountKey, error)
	ListServiceAccountKeys(ctx context.Context, orgID, accountID string) ([]*domain.ServiceAccountKey, error)
	// RevokeServiceAccountKey keeps the row; revoking twice is not an error.
	RevokeServiceAccountKey(ctx context.Context, orgID, accountID, keyID string, at time.Time) error
	// FindServiceAccountKeyByID returns the key, revoked or not, with the standing of its account and org,
	// or nil.
	FindServiceAccountKeyByID(ctx context.Context, keyID string) (*domain.ServiceAccountKey, error)
	TouchServiceAccountKeyLastUsed(ctx context.Context, keyID string, at time.Time) error
}

// ServiceAccountActing is the writes on an account that act for a person. Each runs in one transaction under the
// locks of every IAM write, and refuses the actor without the action as they hold it now (ErrActorNotAllowed) and
// without reach over the account: a key lets its holder act as the account, so the actor must hold everything
// the account holds (ErrBeyondActor), and an account at owner level is for an Owner (ErrOwnerOnly). Disable and
// Enable of ServiceAccountStore judge the same way.
type ServiceAccountActing interface {
	CreateServiceAccountKeyAs(ctx context.Context, actorID string, draft ServiceAccountKeyDraft) (*domain.ServiceAccountKey, error)
	RevokeServiceAccountKeyAs(ctx context.Context, actorID, orgID, accountID, keyID string, at time.Time) error
	DeleteServiceAccountAs(ctx context.Context, actorID, orgID, accountID string) error
}
