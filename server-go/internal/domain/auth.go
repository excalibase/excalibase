package domain

import "time"

// User kinds. A human signs in with a password and may join organizations; a
// service principal exists only to own capability tokens and can do neither.
const (
	UserKindHuman   = "human"
	UserKindService = "service"
)

type User struct {
	ID           string `json:"id"`
	Username     string `json:"username"`
	Email        string `json:"email"`
	PasswordHash string `json:"-"`
	Role         string `json:"role"` // admin, operator, viewer
	Active       bool   `json:"active"`
	// Kind is UserKindHuman or UserKindService. Empty rows predate the column
	// and are read as human.
	Kind string `json:"kind,omitempty"`
	// EmailVerifiedAt is when the account proved it owns Email; nil until then.
	EmailVerifiedAt *time.Time `json:"emailVerifiedAt,omitempty"`
	CreatedAt       *time.Time `json:"createdAt,omitempty"`
	UpdatedAt       *time.Time `json:"updatedAt,omitempty"`
	// CredentialGeneration moves on with a new password, and when an undo of a
	// change of address revokes the account's credentials; a request that read an
	// older one makes none.
	CredentialGeneration int64 `json:"-"`
}

// HumanUsers returns the users that are people, dropping service principals.
// "Is this the first account?" and "is there an admin yet?" are questions
// about people: the platform's own service principals exist before anyone
// has registered.
func HumanUsers(users []*User) []*User {
	humans := make([]*User, 0, len(users))
	for _, u := range users {
		if !u.IsService() {
			humans = append(humans, u)
		}
	}
	return humans
}

// IsService reports whether the user is a service principal.
func (u *User) IsService() bool {
	return u != nil && u.Kind == UserKindService
}

type AccessToken struct {
	TokenHash   string `json:"-"`
	TokenPrefix string `json:"tokenPrefix"`
	UserID      string `json:"userId"`
	// RootMaker is who the token answers to when someone made it for another account: the person, or the service
	// account actor. Empty when the owner made it or it predates the column.
	RootMaker string `json:"-"`
	Name      string `json:"name"`
	// Scopes is a comma-separated list of capability tags ("session",
	// "read", "admin"). Empty = legacy all-purpose token (predates this
	// column). New tokens always carry at least one scope.
	Scopes string `json:"scopes,omitempty"`
	// ProjectID binds the token to one project: every project-scoped route
	// whose path names a different project answers 404. Empty = the token
	// reaches every project its user is a member of.
	ProjectID string `json:"projectId,omitempty"`
	// Permissions is the capability list (<resource>:<action>[:<selector>]).
	// Non-empty makes this a capability token: it reaches only the handlers
	// that declare a matching capability, whatever the owner's role allows.
	// Empty = an ordinary human PAT or session.
	Permissions []string   `json:"permissions,omitempty"`
	CreatedAt   *time.Time `json:"createdAt,omitempty"`
	ExpiresAt   *time.Time `json:"expiresAt,omitempty"`
	LastUsed    *time.Time `json:"lastUsed,omitempty"`
	// KeyID is the public half of an access key (EXC-763); for such a row
	// TokenHash equals it, so every route that names a token by hash names a
	// key by its ID. Empty on a legacy PAT or session.
	KeyID string `json:"keyId,omitempty"`
	// SecretHash is the digest of an access key's secret; empty on a legacy token.
	SecretHash string `json:"-"`
	// Status is "active" or "revoked"; empty reads as active (legacy rows).
	Status string `json:"status,omitempty"`
	// PolicyRef points at the custom policy that narrows this key (EXC-444). Empty
	// means the creator's access narrowed by scopes and project binding. It is set
	// when the key is minted, kept on rotation and never cleared.
	PolicyRef string `json:"policyRef,omitempty"`
	// PolicyOrgID is the org of PolicyRef. A key with a policy works in that org only.
	PolicyOrgID string `json:"policyOrgId,omitempty"`
}

// HasKeyPolicy reports whether the key is narrowed by a policy of its own.
func (t *AccessToken) HasKeyPolicy() bool { return t != nil && t.PolicyRef != "" }

// Access key statuses.
const (
	TokenStatusActive  = "active"
	TokenStatusRevoked = "revoked"
)

// IsAccessKey reports whether the row is an access key rather than a legacy token.
func (t *AccessToken) IsAccessKey() bool { return t != nil && t.KeyID != "" }

// MaxActiveAccessKeys is how many active access keys one person may hold. A
// revoked or expired key frees its slot; legacy tokens are not counted.
const MaxActiveAccessKeys = 2

// MaxRotationGrace is the longest a rotated key may stay valid beside its
// replacement.
const MaxRotationGrace = time.Hour

// EndsWithinGrace reports whether the key expires within the longest grace
// window. A key in the grace window of an earlier rotation always does. Such a
// key is not rotated again: the rotation would leave the owner a key past the cap.
func (t *AccessToken) EndsWithinGrace(now time.Time) bool {
	return t.ExpiresAt != nil && t.ExpiresAt.Sub(now) <= MaxRotationGrace
}

// CountsAgainstKeyCap reports whether the row holds one of its owner's key slots.
func (t *AccessToken) CountsAgainstKeyCap(now time.Time) bool {
	return t.IsAccessKey() && !t.IsRevoked() && (t.ExpiresAt == nil || t.ExpiresAt.After(now))
}

// IsRevoked reports whether the key was revoked. A legacy row has no status
// and is never revoked this way (its revoke deletes the row).
func (t *AccessToken) IsRevoked() bool { return t != nil && t.Status == TokenStatusRevoked }

type AuditEntry struct {
	ID         int64      `json:"id"`
	UserID     string     `json:"userId,omitempty"`
	Action     string     `json:"action"`
	Resource   string     `json:"resource"`
	ResourceID string     `json:"resourceId,omitempty"`
	Details    string     `json:"details,omitempty"`
	IPAddress  string     `json:"ipAddress,omitempty"`
	Timestamp  *time.Time `json:"timestamp"`
	// ProjectID, TokenHash and Via say which project a call acted on, which
	// personal access token made it, and through which door (AuditViaMCP).
	// TokenHash is the id the token routes take, never shown for someone else's token.
	ProjectID string `json:"projectId,omitempty"`
	TokenHash string `json:"-"`
	Via       string `json:"via,omitempty"`
}

// AuditViaMCP marks an audit entry written for a call through the hosted MCP
// endpoint.
const AuditViaMCP = "mcp"

// StudioMFA is a Studio account's second sign-in step (EXC-14). The secret is
// sealed in the vault and never held here.
type StudioMFA struct {
	UserID      string
	EnrolledAt  *time.Time
	LastStep    int64
	Failures    int
	LockedUntil *time.Time
}

// Enrolled reports whether sign-in asks this account for a code. A half-finished
// enrolment does not count.
func (m *StudioMFA) Enrolled() bool { return m != nil && m.EnrolledAt != nil }

// LockedAt reports whether too many wrong codes have the factor shut at now.
func (m *StudioMFA) LockedAt(now time.Time) bool {
	return m != nil && m.LockedUntil != nil && now.Before(*m.LockedUntil)
}
