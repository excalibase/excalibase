// Package membership is the one place that answers "is this person in this
// organisation, and with what". Everything else asks here instead of reading
// org_members or a member's role itself, so the day access moves from a stored
// role to attached policies only this package changes.
//
// Today the answer comes from the stored role alone. The grant is the managed
// policy that reproduces that role, and the role itself while roles exist.
// Nothing is cached: a removal applies to the next request.
package membership

import (
	"context"
	"database/sql"
	"errors"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/authz"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/iam"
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
	// Role is the stored org role, which still decides until policies do.
	Role string
	// Policy is the managed policy that reproduces Role; nil for an unknown role.
	Policy *iam.Policy
}

// GrantsOf is the grants of a membership row. A nil row holds nothing.
func GrantsOf(row *domain.OrgMember) Grants {
	if row == nil {
		return Grants{}
	}
	policy, _ := iam.ManagedForRole(row.Role)
	return Grants{Role: row.Role, Policy: policy}
}

// Holds reports whether the grants allow the action on the org's resources.
func (g Grants) Holds(action authz.Action) bool { return routepolicy.RoleHolds(g.Role, action) }

// AtLeast reports whether the role is at or above minRole; an unknown role is not.
func (g Grants) AtLeast(minRole string) bool { return auth.OrgRoleAtLeast(g.Role, minRole) }

// IsOwner reports whether the grants are the owner's.
func (g Grants) IsOwner() bool { return g.Role == domain.OrgRoleOwner }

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
	row, err := src.GetOrgMember(ctx, orgID, userID)
	if err != nil {
		return nil, err
	}
	if row == nil {
		return nil, nil
	}
	return &Member{Row: row, Grants: GrantsOf(row)}, nil
}

// IsAbsent reports whether err is the store saying there is no such row.
func IsAbsent(err error) bool { return errors.Is(err, sql.ErrNoRows) }

// OrgsOf lists the orgs the user is a member of.
func OrgsOf(ctx context.Context, src OrgLister, userID string) ([]*domain.Org, error) {
	return src.FindOrgsByUser(ctx, userID)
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
