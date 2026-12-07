package handler

import (
	"context"
	"errors"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/authz"
	"github.com/excalibase/provisioning-poc/internal/domain"
)

type fixedMember struct {
	member *domain.OrgMember
	err    error
}

func (f fixedMember) GetOrgMember(context.Context, string, string) (*domain.OrgMember, error) {
	return f.member, f.err
}

func TestMayInOrgSeparatesNoMembershipFromNoAction(t *testing.T) {
	cases := []struct {
		name       string
		lookup     fixedMember
		wantMember bool
		wantMay    bool
	}{
		{"owner holds org:Delete", fixedMember{member: &domain.OrgMember{Role: domain.OrgRoleOwner}}, true, true},
		{"admin is a member without org:Delete", fixedMember{member: &domain.OrgMember{Role: domain.OrgRoleAdmin}}, true, false},
		{"no membership", fixedMember{}, false, false},
		{"lookup error reads as no membership", fixedMember{err: errors.New("down")}, false, false},
		{"unknown role holds nothing", fixedMember{member: &domain.OrgMember{Role: "root"}}, true, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			member, may := mayInOrg(t.Context(), tc.lookup, "org-1", "user-1", authz.OrgDelete)
			if member != tc.wantMember || may != tc.wantMay {
				t.Fatalf("member=%v may=%v, want member=%v may=%v", member, may, tc.wantMember, tc.wantMay)
			}
		})
	}
}
