package service

import (
	"context"
	"errors"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/authz"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/features"
)

// sshPolicy is the person's policies as the enforcing gate reads them, with a fixed answer.
type sshPolicy struct {
	enforcing bool
	allowed   bool
	err       error
	asked     [3]string
	action    authz.Action
}

func (p *sshPolicy) Enforcing(context.Context) bool { return p.enforcing }

func (p *sshPolicy) ProjectAllows(_ context.Context, userID, projectID string, action authz.Action) (bool, error) {
	p.asked, p.action = [3]string{userID, projectID, string(action)}, action
	return p.allowed, p.err
}

func (w *sshWorld) authorizeUnder(policy SSHPolicy) domain.SSHDecision {
	return w.authorizer().WithPolicy(policy).Authorize(context.Background(), sshOpenRequest())
}

// While the policies decide, a tunnel opens for whoever the policies allow the action, and the role is not read.
func TestSSHAuthorize_WhilePoliciesDecideTheRoleIsNotAsked(t *testing.T) {
	w := newSSHWorld()
	w.role = ""
	policy := &sshPolicy{enforcing: true, allowed: true}
	if got := w.authorizeUnder(policy); !got.Allow {
		t.Fatalf("a policy-only person with no member row: %+v", got)
	}
	if policy.asked != [3]string{sshOpenUser, sshOpenProject, string(authz.DatabaseOpenSSHTunnel)} {
		t.Errorf("asked %v: the policies must be asked for this key's user, this database and the tunnel action", policy.asked)
	}
	if w.roleAsked != [2]string{} {
		t.Errorf("the role was read while the policies decide: %v", w.roleAsked)
	}
}

func TestSSHAuthorize_WhilePoliciesDecideADeveloperRowWithoutThePolicyIsRefused(t *testing.T) {
	w := newSSHWorld()
	if got := w.authorizeUnder(&sshPolicy{enforcing: true, allowed: false}); got.Allow || got.Reason != domain.SSHDenyForbidden {
		t.Fatalf("role yes, policy no: %+v", got)
	}
}

func TestSSHAuthorize_UnreadablePoliciesRefuseAsUnavailable(t *testing.T) {
	w := newSSHWorld()
	if got := w.authorizeUnder(&sshPolicy{enforcing: true, err: errors.New("platform database down")}); got.Allow || got.Reason != domain.SSHDenyUnavailable {
		t.Fatalf("%+v, want the unavailable refusal, never a plain no or a yes", got)
	}
}

// With the flag off the role decides, whatever a wired policy would say.
func TestSSHAuthorize_WithTheFlagOffTheRoleDecides(t *testing.T) {
	w := newSSHWorld()
	policy := &sshPolicy{enforcing: false, allowed: false}
	if got := w.authorizeUnder(policy); !got.Allow {
		t.Fatalf("a developer row with the flag off: %+v", got)
	}
	if policy.asked != [3]string{} {
		t.Errorf("the policies were asked with the flag off: %v", policy.asked)
	}
}

// With the flag on and no policy source set, an open is refused, never decided by the role.
func TestSSHAuthorize_FlagOnWithoutAPolicySourceFailsClosed(t *testing.T) {
	w := newSSHWorld()
	on := w.authorizer().WithFlags(features.NewStatic(features.IAMEnforce))
	if got := on.Authorize(context.Background(), sshOpenRequest()); got.Allow || got.Reason != domain.SSHDenyUnavailable {
		t.Fatalf("%+v, want the unavailable refusal though the role would allow", got)
	}
	if w.roleAsked != [2]string{} {
		t.Errorf("the role was read with the flag on: %v", w.roleAsked)
	}
	off := w.authorizer().WithFlags(features.NewStatic())
	if got := off.Authorize(context.Background(), sshOpenRequest()); !got.Allow {
		t.Fatalf("flag off keeps the role: %+v", got)
	}
}
