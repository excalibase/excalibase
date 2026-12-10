package storage

import (
	"context"
	"time"
)

// ServiceAccountPolicyChange is one attach or detach of a policy on a service account: who changes it, which
// policy, and where it applies.
type ServiceAccountPolicyChange struct {
	OrgID            string
	ActorID          string
	ServiceAccountID string
	Policy           PolicyRef
	Scope            string
}

// ServiceAccountPolicy is one attachment of a service account as stored.
type ServiceAccountPolicy struct {
	Policy      PolicyRef
	Scope       string
	Version     int
	DenyBearing bool
	CreatedAt   time.Time
}

// ServiceAccountPolicyStore lets a service account hold policies. An account is no member of the org: it has no
// org_members row, never counts as an Owner or the last one, and its attachments go with the account and the
// org. Writes take the locks of IAMStore in the same order and check, in the transaction and as of now, that the
// acting person holds iam:UpdateMember; anything reaching owner level, held or granted, is for an Owner. As for a
// person, nobody gives or takes away more than they hold (a deny the actor holds counts against what they may give),
// and lifting a deny from an account is for an Owner.
// An account of another org is not found. A disabled or deleted account has no grants.
type ServiceAccountPolicyStore interface {
	// AttachServiceAccountPolicy: a managed policy org-wide replaces the account's current one.
	AttachServiceAccountPolicy(ctx context.Context, change ServiceAccountPolicyChange) error
	DetachServiceAccountPolicy(ctx context.Context, change ServiceAccountPolicyChange) error
	ListServiceAccountPolicies(ctx context.Context, orgID, accountID string) ([]ServiceAccountPolicy, error)
}
