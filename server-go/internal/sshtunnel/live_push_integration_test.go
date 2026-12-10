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
	events := NewEvents(64)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		if err := NewPusher(svc, events, t.Logf).Serve(ctx, listener); err != nil {
			t.Logf("serve: %v", err)
		}
		close(done)
	}()
	t.Cleanup(func() {
		cancel()
		_ = listener.Close()
		<-done
	})
	// Serve resyncs once it listens, which moves the cursor off zero.
	deadline := time.Now().Add(pollPatience)
	for events.Seq() == 0 {
		if time.Now().After(deadline) {
			t.Fatal("the replica never started listening")
		}
		time.Sleep(10 * time.Millisecond)
	}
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
	batch := r.events.Wait(context.Background(), r.cursor, 1500*time.Millisecond)
	r.cursor = batch.Cursor
	return !batch.Resync && len(batch.Close) == 0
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
	if p.sessionClosed(t, opened.SessionID) == "" {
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

func TestLivePush_ANewBanOnTheClientsAddressClosesTheTunnel(t *testing.T) {
	p := newPushLive(t)
	p.wantPushed(t, func(t *testing.T) {
		p.exec(t, `INSERT INTO database_endpoint_bans (project_id, cidr, reason, origin, created_by, expires_at) VALUES ($1, $2, 'manual', 'admin', 'admin', now() + interval '1 hour')`, projectP, clientAddr+"/32")
	})
}

// A hit counter moving on a ban already in force ends no access and sends nothing.
func TestLivePush_ABanHitCounterMovingClosesNothingAndSendsNothing(t *testing.T) {
	p := newPushLive(t)
	p.exec(t, `INSERT INTO database_endpoint_bans (project_id, cidr, reason, origin, created_by, expires_at) VALUES ($1, '203.0.113.0/24', 'manual', 'admin', 'admin', now() + interval '1 hour')`, projectP)
	rep := p.startReplica(t)
	before := rep.events.Seq()
	p.exec(t, `UPDATE database_endpoint_bans SET hits = hits + 1 WHERE project_id = $1`, projectP)
	if !rep.quiet() || rep.events.Seq() != before {
		t.Fatal("a hit counter sent a notification")
	}
}

// Notifications sent before LISTEN connected are lost, so a replica that has just started listening
// asks every poll that holds an earlier cursor for a full recheck.
func TestLivePush_AReplicaThatHasJustStartedListeningResyncsPollsFromBefore(t *testing.T) {
	p := newPushLive(t)
	early := NewEvents(64)
	cursor := early.Wait(context.Background(), "", 0).Cursor
	listener := NewListener(p.dsn)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		_ = NewPusher(p.svc, early, t.Logf).Serve(ctx, listener)
		close(done)
	}()
	t.Cleanup(func() { cancel(); _ = listener.Close(); <-done })
	if batch := early.Wait(ctx, cursor, pollPatience); !batch.Resync {
		t.Fatalf("a poll from before LISTEN: %+v", batch)
	}
}

// A poll that lands on another replica keeps its place: no resync, and the closure is not lost.
func TestLivePush_APollMovingBetweenReplicasNeitherResyncsNorLosesAClosure(t *testing.T) {
	p := newPushLive(t)
	first, second := p.startReplica(t), p.startReplica(t)
	opened := p.open()
	if !opened.Allow {
		t.Fatal("open")
	}
	p.exec(t, `UPDATE ssh_keys SET revoked_at = now() WHERE id = $1`, keyX)
	if got := first.closed(t); !slices.Equal(got, []string{opened.SessionID}) {
		t.Fatalf("first replica pushed %v", got)
	}
	second.cursor = first.cursor
	if !second.quiet() {
		t.Fatal("the second replica sent the closure again or asked for a resync")
	}
	other := p.addMemberZ(t)
	p.exec(t, `UPDATE ssh_keys SET revoked_at = now() WHERE id = $1`, keyZ)
	if got := second.closed(t); !slices.Equal(got, []string{other}) {
		t.Fatalf("after moving, the second replica pushed %v, want [%s]", got, other)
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

// Numbers are drawn before commit: a revoke that draws first and commits last still reaches a poll
// already past the later number, at once and without a resync.
func TestLivePush_TwoRevokesCommittedInReverseNumberOrderBothReachAPollBetweenThem(t *testing.T) {
	p := newPushLive(t)
	memberSession := p.addMemberZ(t)
	rep := p.startReplica(t)
	opened := p.open()
	if !opened.Allow {
		t.Fatal("open")
	}
	ctx := context.Background()
	first, err := p.platform.DB().BeginTx(ctx, nil)
	must(t, err)
	defer func() { _ = first.Rollback() }()
	_, err = first.ExecContext(ctx, `UPDATE ssh_keys SET revoked_at = now() WHERE id = $1`, keyX)
	must(t, err)
	p.exec(t, `UPDATE ssh_keys SET revoked_at = now() WHERE id = $1`, keyZ)
	if got := rep.closed(t); !slices.Equal(got, []string{memberSession}) {
		t.Fatalf("the later number pushed %v, want [%s]", got, memberSession)
	}
	must(t, first.Commit())
	if got := rep.closed(t); !slices.Equal(got, []string{opened.SessionID}) {
		t.Fatalf("the earlier number, committed last, pushed %v, want [%s]", got, opened.SessionID)
	}
}

// A resync's number is announced, so every replica's cursor moves past it in commit order and a
// poll carrying it to another replica is measured against the same history.
func TestLivePush_AResyncNumberIsAnnouncedToEveryReplica(t *testing.T) {
	p := newPushLive(t)
	rep := p.startReplica(t)
	seq, err := NewPostgresStore(p.platform.DB()).NextEventSeq(context.Background())
	must(t, err)
	deadline := time.Now().Add(pollPatience)
	for rep.events.Seq() < seq {
		if time.Now().After(deadline) {
			t.Fatalf("the replica's cursor %d never reached the resync number %d", rep.events.Seq(), seq)
		}
		time.Sleep(10 * time.Millisecond)
	}
}
