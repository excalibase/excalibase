package service

import (
	"context"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/authz"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/iam/policyctx"
)

// The tunnel open follows the policies too, where they have a say: a role that holds the action is not enough
// when a policy denies it, and a policy never opens what the role does not.
func TestSSHAuthorize_FollowsThePoliciesToo(t *testing.T) {
	cases := map[string]struct {
		role   string
		policy policyctx.ProjectPolicyOf
		allow  bool
	}{
		"no policy source: the role decides": {domain.OrgRoleDeveloper, nil, true},
		"a source with no say (flag off)": {domain.OrgRoleDeveloper, func(context.Context, string, string, authz.Action) (bool, error) {
			return true, nil
		}, true},
		"the policy allows":                {domain.OrgRoleDeveloper, policyThat(func(authz.Action) bool { return true }), true},
		"the policy denies the tunnel":     {domain.OrgRoleDeveloper, policyThat(func(a authz.Action) bool { return a != authz.DatabaseOpenSSHTunnel }), false},
		"the policy allows nothing":        {domain.OrgRoleOwner, policyThat(func(authz.Action) bool { return false }), false},
		"a policy does not widen a viewer": {domain.OrgRoleViewer, policyThat(func(authz.Action) bool { return true }), false},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			w := newSSHWorld()
			w.role = tc.role
			authorizer := w.authorizer().WithPolicy(tc.policy)
			if got := authorizer.Authorize(context.Background(), sshOpenRequest()); got.Allow != tc.allow {
				t.Fatalf("got %+v, want allow=%v", got, tc.allow)
			}
		})
	}
}

func TestSSHAuthorize_AsksThePolicyAboutTheKeysUserAndTheDatabase(t *testing.T) {
	w := newSSHWorld()
	var user, project string
	w.authorizer().WithPolicy(func(_ context.Context, userID, projectID string, _ authz.Action) (bool, error) {
		user, project = userID, projectID
		return true, nil
	}).Authorize(context.Background(), sshOpenRequest())
	if user != sshOpenUser || project != sshOpenProject {
		t.Errorf("asked about user %q project %q", user, project)
	}
}

func policyThat(allow func(authz.Action) bool) policyctx.ProjectPolicyOf {
	return func(_ context.Context, _, _ string, action authz.Action) (bool, error) { return allow(action), nil }
}

// A policy that cannot be read is no answer: the open is refused as an unreadable state, not as a denial.
func TestSSHAuthorize_AnUnreadablePolicyIsNotADenial(t *testing.T) {
	w := newSSHWorld()
	unreadable := func(context.Context, string, string, authz.Action) (bool, error) {
		return false, policyctx.ErrUnreadable
	}
	got := w.authorizer().WithPolicy(unreadable).Authorize(context.Background(), sshOpenRequest())
	if got.Allow || got.Reason == domain.SSHDenyForbidden || got.Reason == "" {
		t.Fatalf("got %+v, want a refusal that says the state could not be read", got)
	}
}
