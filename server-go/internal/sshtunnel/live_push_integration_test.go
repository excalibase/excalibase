//go:build integration

package sshtunnel

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/ratelimit"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/testutil/pgstore"
)

const (
	pollPatience = 15 * time.Second
	userZ        = "user-z"
	keyZ         = "sshk_00000000000000000000000000000009"
)

// pushRig is the control plane over a real platform database, plus the
// replicas that listen to it: each its own service, listener and long-poll.
type pushLive struct {
	*liveRig
	dsn string
}

// replica is one control-plane replica's push side.
type replica struct {
	events *Events
	cursor string
}

func newPushLive(t *testing.T) *pushLive {
	t.Helper()
	platform, dsn := pgstore.NewWithURL(t)
	return &pushLive{liveRig: seedLive(t, platform), dsn: dsn}
}

// startReplica runs a listener and pusher over its own service, as one replica does.
func (p *pushLive) startReplica(t *testing.T) *replica {
	t.Helper()
	facts := NewPostgresFacts(p.platform.DB(), p.platform, p.platform, p.platform, p.platform)
	authorizer, err := service.NewSSHAuthorizer(facts, NewBanList(p.platform), "db.example.test")
	must(t, err)
	svc, err := NewService(authorizer, facts, ratelimit.NewPostgres(p.platform.DB()), NewPostgresStore(p.platform.DB()), roomy())
	must(t, err)
	listener := NewListener(p.dsn)
	must(t, Listen(listener))
	events := NewEvents(64)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		NewPusher(svc, events, t.Logf).Run(ctx, listener.NotificationChannel())
		close(done)
	}()
	t.Cleanup(func() {
		cancel()
		_ = listener.Close()
		<-done
	})
	return &replica{events: events, cursor: events.Wait(ctx, "", 0).Cursor}
}

// closed is what the replica's long-poll serves next, within the patience.
func (r *replica) closed(t *testing.T) []string {
	t.Helper()
	batch := r.events.Wait(context.Background(), r.cursor, pollPatience)
	r.cursor = batch.Cursor
	if batch.Resync {
		t.Fatalf("poll asked for a resync: %+v", batch)
	}
	return batch.Close
}

// quiet is true when nothing is pushed for a moment after a change that should close nothing.
func (r *replica) quiet() bool {
	return len(r.events.Wait(context.Background(), r.cursor, 1500*time.Millisecond).Close) == 0
}

func (p *pushLive) sessionClosed(t *testing.T, id string) string {
	t.Helper()
	var reason string
	if err := p.platform.DB().QueryRow(`SELECT COALESCE(close_reason, '') FROM ssh_tunnel_sessions WHERE id = $1 AND closed_at IS NOT NULL`, id).Scan(&reason); err != nil {
		t.Fatalf("session %s is not closed: %v", id, err)
	}
	return reason
}

func (p *pushLive) exec(t *testing.T, query string, args ...any) {
	t.Helper()
	mustExec(t, p.platform.DB(), query, args...)
}

// addMemberZ is a second developer of the org with a key and a tunnel open.
func (p *pushLive) addMemberZ(t *testing.T) string {
	t.Helper()
	ctx := context.Background()
	verified := time.Now()
	must(t, p.platform.CreateUser(ctx, &domain.User{ID: userZ, Username: userZ, Email: "z@example.test", PasswordHash: "x", Role: "user", Active: true, EmailVerifiedAt: &verified}))
	must(t, p.platform.AddOrgMember(ctx, &domain.OrgMember{OrgID: liveOrg, UserID: userZ, Role: domain.OrgRoleDeveloper}))
	seedKeyRow(t, p.platform.DB(), keyZ, userZ)
	opened := p.svc.Open(ctx, service.SSHAuthorizeRequest{KeyID: keyZ, Host: projectP, Port: domain.SSHPortPostgres, ClientIP: clientAddr})
	if !opened.Allow {
		t.Fatalf("member Z open: %+v", opened)
	}
	return opened.SessionID
}

// wantPushed runs change against a replica that holds one tunnel and expects
// exactly that tunnel to be pushed and closed.
func (p *pushLive) wantPushed(t *testing.T, change func(t *testing.T)) {
	t.Helper()
	rep := p.startReplica(t)
	opened := p.open()
	if !opened.Allow {
		t.Fatalf("open: %+v", opened)
	}
	change(t)
	if got := rep.closed(t); !slices.Equal(got, []string{opened.SessionID}) {
		t.Fatalf("pushed %v, want [%s]", got, opened.SessionID)
	}
	if reason := p.sessionClosed(t, opened.SessionID); reason == "" {
		t.Fatal("the session row has no close reason")
	}
}

// One test per trigger of plan 3.3, through the real tables, the real trigger and a real listener.

func TestLivePush_AKeyRevokeClosesTheTunnel(t *testing.T) {
	p := newPushLive(t)
	p.wantPushed(t, func(t *testing.T) { p.exec(t, `UPDATE ssh_keys SET revoked_at = now() WHERE id = $1`, keyX) })
}

func TestLivePush_AnExpiryMovedIntoThePastClosesTheTunnel(t *testing.T) {
	p := newPushLive(t)
	p.wantPushed(t, func(t *testing.T) {
		p.exec(t, `UPDATE ssh_keys SET expires_at = now() - interval '1 second' WHERE id = $1`, keyX)
	})
}

func TestLivePush_ADeletedKeyClosesTheTunnel(t *testing.T) {
	p := newPushLive(t)
	p.wantPushed(t, func(t *testing.T) { p.exec(t, `DELETE FROM ssh_keys WHERE id = $1`, keyX) })
}

func TestLivePush_ARemovedMemberLosesTheTunnel(t *testing.T) {
	p := newPushLive(t)
	p.wantPushed(t, func(t *testing.T) {
		p.exec(t, `DELETE FROM org_members WHERE org_id = $1 AND user_id = $2`, liveOrg, userX)
	})
}

func TestLivePush_ARoleDropToViewerClosesTheTunnel(t *testing.T) {
	p := newPushLive(t)
	p.wantPushed(t, func(t *testing.T) { p.setRole(t, domain.OrgRoleViewer) })
}

func TestLivePush_ARoleChangeThatStillAllowsClosesNothing(t *testing.T) {
	p := newPushLive(t)
	rep := p.startReplica(t)
	if !p.open().Allow {
		t.Fatal("open")
	}
	p.setRole(t, domain.OrgRoleAdmin)
	if !rep.quiet() {
		t.Fatal("a role that still allows closed the tunnel")
	}
}

func TestLivePush_ADeactivatedUserLosesTheTunnel(t *testing.T) {
	p := newPushLive(t)
	p.wantPushed(t, func(t *testing.T) { p.exec(t, `UPDATE users SET active = false WHERE id = $1`, userX) })
}

func TestLivePush_AnAbuseSuspensionClosesTheTunnel(t *testing.T) {
	p := newPushLive(t)
	p.wantPushed(t, func(t *testing.T) {
		p.exec(t, `INSERT INTO abuse_suspensions (user_id, email, reason) VALUES ($1, 'x@example.test', 'test')`, userX)
	})
}

// The org's owner is suspended: a member who is not suspended loses the tunnel too.
func TestLivePush_AnOrgSuspensionClosesAnotherMembersTunnel(t *testing.T) {
	p := newPushLive(t)
	memberSession := p.addMemberZ(t)
	rep := p.startReplica(t)
	p.exec(t, `INSERT INTO abuse_suspensions (user_id, email, reason) VALUES ($1, 'x@example.test', 'test')`, userX)
	if got := rep.closed(t); !slices.Contains(got, memberSession) {
		t.Fatalf("pushed %v, want it to hold member Z's %s", got, memberSession)
	}
	p.sessionClosed(t, memberSession)
}

func TestLivePush_TurningTheProjectSwitchOffClosesTheTunnel(t *testing.T) {
	p := newPushLive(t)
	p.wantPushed(t, func(t *testing.T) {
		if _, _, err := p.platform.SetSSHTunnelSwitch(context.Background(), projectP, domain.SSHTunnelSwitch{}, userX); err != nil {
			t.Fatal(err)
		}
	})
}

func TestLivePush_AnAllowListThatLeavesTheClientOutClosesTheTunnel(t *testing.T) {
	p := newPushLive(t)
	p.wantPushed(t, func(t *testing.T) {
		p.exec(t, `INSERT INTO database_endpoint_allowed_sources (project_id, access, sources) VALUES ($1, 'listed', '{198.51.100.0/24}')`, projectP)
	})
}

func TestLivePush_APausedProjectClosesTheTunnel(t *testing.T) {
	p := newPushLive(t)
	p.wantPushed(t, func(t *testing.T) {
		p.exec(t, `UPDATE database_instances SET status = 'PAUSED' WHERE project_id = $1`, projectP)
	})
}

func TestLivePush_ADeletedProjectClosesTheTunnel(t *testing.T) {
	p := newPushLive(t)
	p.wantPushed(t, func(t *testing.T) { p.exec(t, `DELETE FROM database_instances WHERE project_id = $1`, projectP) })
}

// A change to another project, another user or another key closes nothing of ours.
func TestLivePush_AChangeElsewhereClosesNothing(t *testing.T) {
	p := newPushLive(t)
	rep := p.startReplica(t)
	if !p.open().Allow {
		t.Fatal("open")
	}
	p.exec(t, `INSERT INTO project_ssh_tunnel (project_id, enabled) VALUES ('proj-other00001', true)`)
	p.exec(t, `UPDATE database_instances SET tags = 'x' WHERE project_id = $1`, projectP)
	if !rep.quiet() {
		t.Fatal("a change elsewhere closed our tunnel")
	}
}

// Cross-replica: the change is made through one connection; the long-poll of every replica serves the closure.
func TestLivePush_EveryReplicaHearsAChangeMadeThroughAnother(t *testing.T) {
	p := newPushLive(t)
	first, second := p.startReplica(t), p.startReplica(t)
	opened := p.open()
	if !opened.Allow {
		t.Fatal("open")
	}
	p.exec(t, `UPDATE ssh_keys SET revoked_at = now() WHERE id = $1`, keyX)
	for name, rep := range map[string]*replica{"first": first, "second": second} {
		if got := rep.closed(t); !slices.Equal(got, []string{opened.SessionID}) {
			t.Errorf("%s replica pushed %v", name, got)
		}
	}
}

// The listener's connection is the one place a push can be lost: after it drops, polls are told to recheck.
func TestLivePush_ADroppedListenerConnectionAsksForAFullRecheck(t *testing.T) {
	p := newPushLive(t)
	rep := p.startReplica(t)
	p.exec(t, `SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE query LIKE 'LISTEN%' AND pid <> pg_backend_pid()`)
	batch := rep.events.Wait(context.Background(), rep.cursor, pollPatience)
	if !batch.Resync {
		t.Fatalf("after the listener reconnected: %+v", batch)
	}
}
