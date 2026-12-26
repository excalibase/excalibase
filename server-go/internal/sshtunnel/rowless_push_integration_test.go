//go:build integration

package sshtunnel

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/credgen"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/iam"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// A developer of one project has no member row. Removing them closes their tunnel at once, as for a member.
func TestPush_RemovingSomeoneWithoutAMemberRowClosesTheirTunnel(t *testing.T) {
	p := newPushLive(t)
	ctx := credgen.Unchecked(context.Background())
	const owner = "user-owner"
	verified := time.Now()
	must(t, p.platform.CreateUser(ctx, &domain.User{ID: owner, Username: owner, Email: "owner@example.test", PasswordHash: "x", Role: "user", Active: true, EmailVerifiedAt: &verified}))
	must(t, p.platform.AddOrgMember(ctx, &domain.OrgMember{OrgID: liveOrg, UserID: owner, Role: domain.OrgRoleOwner, AddedBy: owner}))
	session := p.addMemberZ(t)
	project, err := p.platform.ProjectForDatabase(ctx, projectP)
	must(t, err)
	role, _ := iam.ManagedForRole(domain.OrgRoleDeveloper)
	who := storage.MemberChange{OrgID: liveOrg, ActorID: owner, UserID: userZ}
	held := storage.AttachmentChange{MemberChange: who, Policy: storage.PolicyRef{Managed: role.ID()}, Scope: iam.ProjectScope(project.ID)}
	must(t, p.platform.AttachPolicy(ctx, held))
	held.Scope = iam.ScopeAll
	must(t, p.platform.DetachPolicy(ctx, held))
	if member, err := p.platform.GetOrgMember(ctx, liveOrg, userZ); err == nil {
		t.Fatalf("still has a member row: %+v", member)
	}
	request := service.SSHAuthorizeRequest{KeyID: keyZ, Host: projectP, Port: domain.SSHPortPostgres, ClientIP: clientAddr}
	if opened := p.svc.Open(ctx, request); !opened.Allow {
		t.Fatalf("a developer of the project cannot open: %+v", opened)
	}
	rep := p.startReplica(t)

	must(t, p.platform.RemovePrincipal(ctx, who))

	closed := rep.closed(t)
	reason := p.sessionClosed(t, session)
	if !slices.Contains(closed, session) || reason != recheckCloseReason+string(domain.SSHDenyForbidden) {
		t.Fatalf("closed %v, reason %q", closed, reason)
	}
	if opened := p.svc.Open(ctx, request); opened.Allow {
		t.Fatalf("a removed person still opens a tunnel: %+v", opened)
	}
}
