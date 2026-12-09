package storage

import (
	"context"
	"errors"
	"time"
)

// Refusals of the IAM store. Each is a distinct answer so a later route can say what is wrong.
var (
	ErrOrgNotFound           = errors.New("organization not found")
	ErrPolicyNotFound        = errors.New("policy not found")
	ErrPolicyNameTaken       = errors.New("a policy with this name exists in the organization")
	ErrPolicyNameInvalid     = errors.New("a policy name is 1 to 128 characters")
	ErrPolicyLimitReached    = errors.New("the organization holds the most policies it may")
	ErrPolicyAttached        = errors.New("the policy is still attached to someone")
	ErrPolicyDenyFlagChanged = errors.New("an edit cannot add the first deny to a policy or remove its last one")
	ErrAttachmentLimit       = errors.New("a person holds the most attachments they may")
	ErrAttachmentExists      = errors.New("the policy is already attached there")
	ErrAttachmentNotFound    = errors.New("the policy is not attached there")
	ErrRoleInvalid           = errors.New("not an organization role")
	ErrScopeInvalid          = errors.New("a scope is * or project/{project id}")
	ErrAccountableOwner      = errors.New("the accountable owner keeps an owner row and no deny")
	ErrMembershipRaced       = errors.New("membership changed meanwhile; retry")
	ErrActorNotAllowed       = errors.New("the acting person may not make this change")
)

// Limits of one organization and one person.
const (
	MaxPoliciesPerOrg       = 50
	MaxAttachmentsPerPerson = 10
	MaxPolicyNameLength     = 128
)

// IAMPolicy is a custom policy as stored. Document is the canonical JSON.
type IAMPolicy struct {
	ID          string
	OrgID       string
	Name        string
	Document    []byte
	Version     int
	DenyBearing bool
	CreatedBy   string
	CreatedAt   time.Time
	UpdatedAt   time.Time
}

// PolicyDraft is a new custom policy. Document is validated by the policy engine before it is stored.
// CreatedBy is the acting person: the store checks their right in the transaction and records them.
type PolicyDraft struct {
	OrgID     string
	Name      string
	Document  []byte
	CreatedBy string
}

// PolicyChange names a policy and who edits or deletes it.
type PolicyChange struct {
	OrgID    string
	ActorID  string
	PolicyID string
}

// PolicyRef names a managed policy or a custom one; exactly one is set.
type PolicyRef struct {
	Managed  string
	CustomID string
}

// AttachmentChange is one attach or detach: who changes whom, which policy, and where it applies.
type AttachmentChange struct {
	MemberChange
	Policy PolicyRef
	Scope  string
}

// RowlessPrincipal holds attachments in an org but has no org_members row, so the flag-off server
// sees them as outsiders.
type RowlessPrincipal struct {
	OrgID       string
	UserID      string
	Email       string
	Username    string
	Attachments int
}

// IAMStore writes access policies and attachments. A person who holds an org-wide managed role and no
// deny keeps an org_members row; everyone else holds attachments only. Every change runs in one
// transaction under the locks of the member functions, and keeps at least one such owner in the org.
// Every write also checks, in that transaction and as of now, that the acting person holds the right:
// iam:UpdateMember or iam:RemoveMember from their attachments for the member operations, and an Admin or
// Owner row with no deny for policy writes (the catalogue names no action for them). A change that grants,
// detaches or edits anything reaching owner level, or touches a person who holds it, is for an Owner only.
//
// NO ROUTE MAY CALL THESE BEFORE THE IAM API PHASE ADDS WHAT IS MISSING (plan EXC-444 2.6):
//   - containment: the actor's effective access must cover what they grant, detach or edit, so an
//     Admin cannot attach to themselves a policy wider than their own, nor detach a deny an Owner set;
//   - invites for a person who already holds attachments must be refused or go through this store,
//     or accepting wipes their deny and project grants;
//   - attaching to someone who never accepted an invite must be refused.
type IAMStore interface {
	CreatePolicy(ctx context.Context, draft PolicyDraft) (*IAMPolicy, error)
	// EditPolicy bumps the version. It refuses an edit that adds the first deny or removes the last.
	EditPolicy(ctx context.Context, change PolicyChange, document []byte) (*IAMPolicy, error)
	// DeletePolicy refuses a policy that is still attached with ErrPolicyAttached.
	DeletePolicy(ctx context.Context, change PolicyChange) error
	ListPolicies(ctx context.Context, orgID string) ([]*IAMPolicy, error)

	// AttachPolicy: a managed policy org-wide is a role change and replaces the person's current one.
	AttachPolicy(ctx context.Context, change AttachmentChange) error
	DetachPolicy(ctx context.Context, change AttachmentChange) error
	// ChangePrincipalRole replaces the org-wide managed role of someone who holds one, member row or not.
	ChangePrincipalRole(ctx context.Context, change MemberChange, role string) error
	// RemovePrincipal removes the person's membership and every attachment, rowless people included.
	RemovePrincipal(ctx context.Context, change MemberChange) error
	ListRowlessPrincipals(ctx context.Context, orgID string) ([]*RowlessPrincipal, error)
}
