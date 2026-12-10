package domain

import (
	"regexp"
	"time"
)

// ServiceAccountIDPrefix starts every service account ID; the table refuses any other.
const ServiceAccountIDPrefix = "sa-"

// ServiceAccountKeyPrefix starts every service account key ID, so an ID names one table.
const ServiceAccountKeyPrefix = "EXSK"

// ServiceAccountActorPrefix starts the name a service account is recorded under wherever a person's id would be
// (a deploy's author, an audit row's actor). No user id carries it.
const ServiceAccountActorPrefix = "service-account:"

// ServiceAccountActor is the name the account is recorded under.
func ServiceAccountActor(accountID string) string { return ServiceAccountActorPrefix + accountID }

// serviceAccountName is a short lowercase slug, as the platform's own service principals use.
var serviceAccountName = regexp.MustCompile(`^[a-z][a-z0-9-]{1,39}$`)

// ValidServiceAccountName reports whether name is a lowercase slug of 2 to 40 characters.
func ValidServiceAccountName(name string) bool { return serviceAccountName.MatchString(name) }

// ServiceAccount is a machine identity owned by one organisation. It is never a users row.
type ServiceAccount struct {
	ID         string     `json:"id"`
	OrgID      string     `json:"orgId"`
	Name       string     `json:"name"`
	DisabledAt *time.Time `json:"disabledAt,omitempty"`
	CreatedBy  string     `json:"createdBy,omitempty"`
	CreatedAt  time.Time  `json:"createdAt"`
}

// ServiceAccountKey is one key of a service account. The secret is shown once, at creation, and only its
// digest is stored.
type ServiceAccountKey struct {
	KeyID            string     `json:"keyId"`
	ServiceAccountID string     `json:"serviceAccountId"`
	OrgID            string     `json:"orgId"`
	Name             string     `json:"name,omitempty"`
	SecretHash       string     `json:"-"`
	Status           string     `json:"status"`
	ExpiresAt        time.Time  `json:"expiresAt"`
	CreatedBy        string     `json:"createdBy,omitempty"`
	CreatedAt        time.Time  `json:"createdAt"`
	LastUsed         *time.Time `json:"lastUsed,omitempty"`
	RevokedAt        *time.Time `json:"revokedAt,omitempty"`
	// AccountDisabled and OrgSuspended are read with the key by FindServiceAccountKeyByID, so one query judges
	// the key and the standing of what it acts for. OrgSuspended is true when the org's owner is
	// abuse-suspended or inactive.
	AccountDisabled bool `json:"-"`
	OrgSuspended    bool `json:"-"`
	// MakerSuspended is true when the person who made the key is abuse-suspended, inactive or gone. The key is
	// refused while it holds and works again when they are reactivated; it stays active and is not revoked.
	// The listing shows it so an active key that is refused says why.
	MakerSuspended bool `json:"makerSuspended,omitempty"`
}

// IsRevoked reports whether the key was revoked.
func (k *ServiceAccountKey) IsRevoked() bool { return k != nil && k.Status == TokenStatusRevoked }

// ExpiredAt reports whether the key's expiry has passed at now.
func (k *ServiceAccountKey) ExpiredAt(now time.Time) bool { return now.After(k.ExpiresAt) }
