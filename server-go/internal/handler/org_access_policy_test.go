package handler

import (
	"context"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/authz"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/iam/policyctx"
)

// orgSpy is a checker whose org answer is a function of the resource and action, recording what it was asked.
type orgSpy struct {
	allow    func(resource string, action authz.Action) bool
	user     string
	org      string
	resource string
}

func (s *orgSpy) ForProject(context.Context, string, string) func(authz.Action) bool {
	return func(authz.Action) bool { return false }
}

func (s *orgSpy) ForOrg(_ context.Context, userID, orgID, resource string) func(authz.Action) bool {
	s.user, s.org, s.resource = userID, orgID, resource
	return func(action authz.Action) bool { return s.allow(resource, action) }
}

// Where the policies have a say, the role and the policies must both allow; where they have none, the role decides.
func TestMayInOrgFollowsThePoliciesToo(t *testing.T) {
	owner := fixedMember{member: &domain.OrgMember{Role: domain.OrgRoleOwner}}
	cases := []struct {
		name    string
		checker policyctx.Checker
		wantMay bool
	}{
		{"no checker: the role decides", nil, true},
		{"role and policy allow", &orgSpy{allow: func(string, authz.Action) bool { return true }}, true},
		{"a deny refuses what the role allows", &orgSpy{allow: func(string, authz.Action) bool { return false }}, false},
	}
	for _, tc := range cases {
		ctx := t.Context()
		if tc.checker != nil {
			ctx = policyctx.With(ctx, tc.checker)
		}
		member, may := mayInOrg(ctx, owner, "org-1", "user-1", authz.OrgDelete)
		if !member || may != tc.wantMay {
			t.Errorf("%s: member=%v may=%v, want member and may=%v", tc.name, member, may, tc.wantMay)
		}
	}
}

func TestMayInOrgAsksAboutThePersonTheOrgAndTheOrgResource(t *testing.T) {
	spy := &orgSpy{allow: func(string, authz.Action) bool { return true }}
	owner := fixedMember{member: &domain.OrgMember{Role: domain.OrgRoleOwner}}
	mayInOrg(policyctx.With(t.Context(), spy), owner, "org-1", "user-1", authz.OrgDelete)
	if spy.user != "user-1" || spy.org != "org-1" || spy.resource != "org" {
		t.Errorf("asked about user %q org %q resource %q", spy.user, spy.org, spy.resource)
	}
	mayInOrgOn(policyctx.With(t.Context(), spy), owner, "org-1", "project/prj-aaaaaaaaaaaa", "user-1", authz.ProjectDelete)
	if spy.resource != "project/prj-aaaaaaaaaaaa" {
		t.Errorf("asked about resource %q", spy.resource)
	}
}

// A person who is not a member, or whose role holds nothing, is refused without the policies being asked to allow it.
func TestMayInOrgNeverLetsAPolicyWidenTheRole(t *testing.T) {
	spy := &orgSpy{allow: func(string, authz.Action) bool { return true }}
	ctx := policyctx.With(t.Context(), spy)
	if member, may := mayInOrg(ctx, fixedMember{}, "org-1", "user-1", authz.OrgDelete); member || may {
		t.Errorf("a non-member: member=%v may=%v", member, may)
	}
	admin := fixedMember{member: &domain.OrgMember{Role: domain.OrgRoleAdmin}}
	if member, may := mayInOrg(ctx, admin, "org-1", "user-1", authz.OrgDelete); !member || may {
		t.Errorf("an admin asking for org:Delete: member=%v may=%v", member, may)
	}
}
