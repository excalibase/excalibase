// Package membership is the one place that answers "is this person in this
// organisation, and with what". Everything else asks here instead of reading
// org_members or a member's role itself, so the day access moves from a stored
// role to attached policies only this package changes.
//
// The answer comes from the stored role, until FEATURE_IAMENFORCE is on: the enforcing gate then puts the person's
// policies on the request, and a person is in the org when an attachment of theirs reaches it, and holds what those
// policies allow. The stored role decides nothing then; it is shown only as the role of the managed policy.
// Nothing is cached across requests: a removal applies to the next one.
package membership

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/authz"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/iam/policyctx"
	"github.com/excalibase/provisioning-poc/internal/routepolicy"
)

// Getter reads one membership row. The store implements it; a handler's own
// narrow interface embeds it.
type Getter interface {
	GetOrgMember(ctx context.Context, orgID, userID string) (*domain.OrgMember, error)
}

// OrgLister lists the orgs a user belongs to.
type OrgLister interface {
	FindOrgsByUser(ctx context.Context, userID string) ([]*domain.Org, error)
}

// MemberLister lists the members of one org.
type MemberLister interface {
	ListOrgMembers(ctx context.Context, orgID string) ([]*domain.OrgMember, error)
}

// Grants is what a member may do in the org.
type Grants struct {
	// Role is the stored org role, which still decides until policies do; then it is the role of the managed
	// policy, for display.
	Role string
	// standing is the person's policies while they decide; nil while the role does.
	standing policyctx.Standing
}

// GrantsOf is the grants of a membership row. A nil row holds nothing.
func GrantsOf(row *domain.OrgMember) Grants {
	if row == nil {
		return Grants{}
	}
	return Grants{Role: row.Role}
}

// Holds reports whether the grants allow the action on the org's resources.
func (g Grants) Holds(action authz.Action) bool {
	if g.standing != nil {
		return g.standing.May(action)
	}
	return routepolicy.RoleHolds(g.Role, action)
}

// AtLeast reports whether the role is at or above minRole; an unknown role is not. While the policies decide no
// role is asked: the answer is no.
func (g Grants) AtLeast(minRole string) bool {
	return g.standing == nil && auth.OrgRoleAtLeast(g.Role, minRole)
}

// IsOwner reports whether the grants are the owner's; while the policies decide, no stored role says so.
func (g Grants) IsOwner() bool { return g.standing == nil && g.Role == domain.OrgRoleOwner }

// Member is a person in an org: the row for display and the grants for decisions.
type Member struct {
	Row *domain.OrgMember
	Grants
}

// Of answers for one person in one org. It has three outcomes that callers keep
// apart: (nil, nil) is not a member, (member, nil) is a member, and an error is
// "could not tell". An error is never a membership; a caller that refuses on it
// must keep doing so, and one that widens on "not a member" must not read it as
// that. The error is the store's own, unchanged: Postgres reports a missing row
// as a wrapped sql.ErrNoRows, which IsAbsent recognises.
func Of(ctx context.Context, src Getter, orgID, userID string) (*Member, error) {
	if standing := policyctx.OrgStanding(ctx, userID, orgID); standing != nil {
		return ofStanding(standing)
	}
	row, err := src.GetOrgMember(ctx, orgID, userID)
	if err != nil {
		return nil, err
	}
	if row == nil {
		return nil, nil
	}
	return &Member{Row: row, Grants: GrantsOf(row)}, nil
}

// ofStanding is Of for a person the policies decide: a member has an attachment that reaches the org, and has no
// member row to show; an unreadable policy is the error, never a membership.
func ofStanding(standing policyctx.Standing) (*Member, error) {
	member, err := standing.Member()
	if err != nil || !member {
		return nil, err
	}
	return &Member{Grants: Grants{Role: standing.Role(), standing: standing}}, nil
}

// IsAbsent reports whether err is the store saying there is no such row.
func IsAbsent(err error) bool { return errors.Is(err, sql.ErrNoRows) }

// AttachedOrgLister lists the orgs where a person holds an attachment, whatever their member rows say.
type AttachedOrgLister interface {
	FindOrgsByAttachment(ctx context.Context, userID string) ([]*domain.Org, error)
}

// OrgsOf lists the orgs the user is a member of. While the policies decide it is the orgs an attachment of
// theirs reaches, each with the role of its managed policy; a read that fails is policyctx.ErrUnreadable and a
// source that cannot list attachments refuses, never a list with orgs missing. A key that carries a policy works
// in that policy's org only, so it lists that org alone.
func OrgsOf(ctx context.Context, src OrgLister, userID string) ([]*domain.Org, error) {
	orgs, err := personOrgs(ctx, src, userID)
	if err != nil {
		return nil, err
	}
	return keyOrgOnly(auth.GetToken(ctx), orgs), nil
}

// keyOrgOnly keeps the org of the key's policy when the request's key carries one, and every org otherwise.
func keyOrgOnly(token *domain.AccessToken, orgs []*domain.Org) []*domain.Org {
	if !token.HasKeyPolicy() {
		return orgs
	}
	kept := []*domain.Org{}
	for _, org := range orgs {
		if org.ID == token.PolicyOrgID {
			kept = append(kept, org)
		}
	}
	return kept
}

func personOrgs(ctx context.Context, src OrgLister, userID string) ([]*domain.Org, error) {
	if !policyctx.Enforcing(ctx) {
		return src.FindOrgsByUser(ctx, userID)
	}
	attached, ok := src.(AttachedOrgLister)
	if !ok {
		return nil, policyctx.ErrUnreadable
	}
	rows, err := src.FindOrgsByUser(ctx, userID)
	if err != nil {
		return nil, fmt.Errorf("%w: list the orgs by member row: %v", policyctx.ErrUnreadable, err)
	}
	more, err := attached.FindOrgsByAttachment(ctx, userID)
	if err != nil {
		return nil, fmt.Errorf("%w: list the orgs by attachment: %v", policyctx.ErrUnreadable, err)
	}
	return orgsReached(ctx, userID, append(rows, more...))
}

// orgsReached keeps each distinct org the policies of the person reach, as a copy that shows their policy's role.
func orgsReached(ctx context.Context, userID string, candidates []*domain.Org) ([]*domain.Org, error) {
	seen := map[string]bool{}
	reached := []*domain.Org{}
	for _, candidate := range candidates {
		if seen[candidate.ID] {
			continue
		}
		seen[candidate.ID] = true
		standing := policyctx.OrgStanding(ctx, userID, candidate.ID)
		member, err := standing.Member()
		if err != nil {
			return nil, err
		}
		if member {
			shown := *candidate
			shown.Role = standing.Role()
			reached = append(reached, &shown)
		}
	}
	return reached, nil
}

// Members lists the members of the org.
func Members(ctx context.Context, src MemberLister, orgID string) ([]*domain.OrgMember, error) {
	return src.ListOrgMembers(ctx, orgID)
}

// OwnerAddresses are the addresses of the owners among members; an owner with
// no address is left out.
func OwnerAddresses(members []*domain.OrgMember) []string {
	var owners []string
	for _, member := range members {
		if GrantsOf(member).IsOwner() && member.Email != "" {
			owners = append(owners, member.Email)
		}
	}
	return owners
}

// PolicyOwnerLister lists the addresses of the people who hold the owner-level managed policy in an org.
type PolicyOwnerLister interface {
	PolicyOwnerAddresses(ctx context.Context, orgID string) ([]string, error)
}

// OwnerPolicy makes the recipients of an "owners" mail follow the policies while they decide. Enforcing is
// read on each use, since a mail is sent with no request to say so.
type OwnerPolicy struct {
	Enforcing func(ctx context.Context) bool
	Owners    PolicyOwnerLister
}

var errNoPolicyOwners = errors.New("no store to read the owners' policies from")

// OwnerRecipients are the addresses an "owners" mail goes to: the owner rows' while the roles decide, and while
// the policies decide those of the people who hold the owner-level managed policy, whatever the rows say. A
// read that fails is an error, never a shorter list.
func OwnerRecipients(ctx context.Context, members MemberLister, orgID string, policy *OwnerPolicy) ([]string, error) {
	if policy != nil && policy.Enforcing != nil && policy.Enforcing(ctx) {
		if policy.Owners == nil {
			return nil, errNoPolicyOwners
		}
		return policy.Owners.PolicyOwnerAddresses(ctx, orgID)
	}
	rows, err := Members(ctx, members, orgID)
	if err != nil {
		return nil, err
	}
	return OwnerAddresses(rows), nil
}
