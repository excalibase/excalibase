//go:build integration

package sshtunnel

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/credgen"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/iam/enforce"
	"github.com/excalibase/provisioning-poc/internal/ratelimit"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/testutil/pgstore"
)

const (
	pollPatience = 15 * time.Second
	userZ        = "user-z"
	keyZ         = "sshk_00000000000000000000000000000009"
	userW        = "user-w"
	keyW         = "sshk_00000000000000000000000000000008"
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
	return p.startReplicaWith(t, func(svc pushService) pushService { return svc })
}

// startReplicaWith is startReplica with the replica's push service wrapped, to slow it down. It
// returns once the replica listens: its start-up resync has reached a poll from before it.
func (p *pushLive) startReplicaWith(t *testing.T, wrap func(pushService) pushService) *replica {
	t.Helper()
	facts := NewPostgresFacts(p.platform.DB(), p.platform, p.platform, p.platform, p.platform)
	authorizer, err := service.NewSSHAuthorizer(facts, NewBanList(p.platform), "db.example.test")
	must(t, err)
	authorizer.WithPolicy(enforce.New(enforce.Options{Directory: p.platform, Grants: p.platform}))
	store := NewPostgresStore(p.platform.DB())
	svc, err := NewService(authorizer, facts, ratelimit.NewPostgres(p.platform.DB()), store, newGuard(t, NewPostgresEdgeStore(p.platform.DB())), roomy())
	must(t, err)
	listener := NewListener(p.dsn)
	events := NewEvents(store, testRequery)
	before := waitOnce(t, events, "", 0).Cursor
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		if err := NewPusher(wrap(svc), store, events, t.Logf).Serve(ctx, listener); err != nil {
			t.Logf("serve: %v", err)
		}
		close(done)
	}()
	t.Cleanup(func() {
		cancel()
		_ = listener.Close()
		<-done
	})
	started := waitOnce(t, events, before, pollPatience)
	if !started.Resync {
		t.Fatalf("the replica never started listening: %+v", started)
	}
	return &replica{events: events, cursor: started.Cursor}
}

// testRequery is how often a waiting test poll reads the log again without a notification.
const testRequery = 200 * time.Millisecond

func waitOnce(t *testing.T, events *Events, after string, maxWait time.Duration) Batch {
	t.Helper()
	batch, err := events.Wait(context.Background(), after, maxWait)
	must(t, err)
	return batch
}

// closed is what the replica's long-poll serves next, within the patience.
func (r *replica) closed(t *testing.T) []string {
	t.Helper()
	batch := waitOnce(t, r.events, r.cursor, pollPatience)
	r.cursor = batch.Cursor
	if batch.Resync {
		t.Fatalf("poll asked for a resync: %+v", batch)
	}
	return batch.Close
}

// quiet is true when nothing is pushed for a moment after a change that should close nothing.
func (r *replica) quiet(t *testing.T) bool {
	t.Helper()
	batch := waitOnce(t, r.events, r.cursor, 1500*time.Millisecond)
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
	return p.addMember(t, userZ, keyZ)
}

// addMember is another developer of the org with a key and a tunnel open.
func (p *pushLive) addMember(t *testing.T, userID, keyID string) string {
	t.Helper()
	ctx := context.Background()
	verified := time.Now()
	must(t, p.platform.CreateUser(ctx, &domain.User{ID: userID, Username: userID, Email: userID + "@example.test", PasswordHash: "x", Role: "user", Active: true, EmailVerifiedAt: &verified}))
	must(t, p.platform.AddOrgMember(credgen.Unchecked(ctx), &domain.OrgMember{OrgID: liveOrg, UserID: userID, Role: domain.OrgRoleDeveloper, AddedBy: userID}))
	seedKeyRow(t, p.platform.DB(), keyID, userID)
	opened := p.svc.Open(ctx, service.SSHAuthorizeRequest{KeyID: keyID, Host: projectP, Port: domain.SSHPortPostgres, ClientIP: clientAddr})
	if !opened.Allow {
		t.Fatalf("member %s open: %+v", userID, opened)
	}
	return opened.SessionID
}

// gatedPush holds the replica's pushes for one key while closed, so that replica handles that change
// after the others.
type gatedPush struct {
	pushService
	key  string
	mu   sync.Mutex
	gate chan struct{}
}

func (g *gatedPush) Push(ctx context.Context, scope Scope, reason string) ([]string, error) {
	g.mu.Lock()
	gate := g.gate
	g.mu.Unlock()
	if gate != nil && scope.KeyID == g.key {
		select {
		case <-gate:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return g.pushService.Push(ctx, scope, reason)
}

func (g *gatedPush) hold() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.gate = make(chan struct{})
}

func (g *gatedPush) release() {
	g.mu.Lock()
	defer g.mu.Unlock()
	close(g.gate)
	g.gate = nil
}

func (g *gatedPush) releaseIfHeld() {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.gate != nil {
		close(g.gate)
		g.gate = nil
	}
}

// settle moves every replica's cursor past the start-up resyncs of all of them.
func settle(t *testing.T, replicas ...*replica) {
	t.Helper()
	now := waitOnce(t, replicas[0].events, "", 0).Cursor
	for _, rep := range replicas {
		rep.cursor = now
	}
}

// collect polls rep until every wanted session was served or the patience runs out, and returns what was served.
func (r *replica) collect(t *testing.T, served []string, want ...string) []string {
	t.Helper()
	deadline := time.Now().Add(pollPatience)
	for !containsAll(served, want) && time.Now().Before(deadline) {
		batch := waitOnce(t, r.events, r.cursor, time.Until(deadline))
		r.cursor = batch.Cursor
		if batch.Resync {
			t.Fatalf("poll asked for a resync: %+v", batch)
		}
		served = append(served, batch.Close...)
	}
	return served
}

func containsAll(have, want []string) bool {
	for _, id := range want {
		if !slices.Contains(have, id) {
			return false
		}
	}
	return true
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
	if !rep.quiet(t) {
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
	if !rep.quiet(t) {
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
	p.exec(t, `UPDATE database_endpoint_bans SET hits = hits + 1 WHERE project_id = $1`, projectP)
	if !rep.quiet(t) {
		t.Fatal("a hit counter closed something")
	}
}

// Notifications sent before LISTEN connected are lost, so a replica that has just started listening
// asks every poll that holds an earlier cursor for a full recheck.
func TestLivePush_AReplicaThatHasJustStartedListeningResyncsPollsFromBefore(t *testing.T) {
	p := newPushLive(t)
	store := NewPostgresStore(p.platform.DB())
	early := NewEvents(store, testRequery)
	cursor := waitOnce(t, early, "", 0).Cursor
	listener := NewListener(p.dsn)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		_ = NewPusher(p.svc, store, early, t.Logf).Serve(ctx, listener)
		close(done)
	}()
	t.Cleanup(func() { cancel(); _ = listener.Close(); <-done })
	if batch := waitOnce(t, early, cursor, pollPatience); !batch.Resync {
		t.Fatalf("a poll from before LISTEN: %+v", batch)
	}
}

// A poll that lands on another replica keeps its place: no resync, and the closure is not lost.
func TestLivePush_APollMovingBetweenReplicasNeitherResyncsNorLosesAClosure(t *testing.T) {
	p := newPushLive(t)
	first, second := p.startReplica(t), p.startReplica(t)
	settle(t, first, second)
	opened := p.open()
	if !opened.Allow {
		t.Fatal("open")
	}
	p.exec(t, `UPDATE ssh_keys SET revoked_at = now() WHERE id = $1`, keyX)
	if got := first.closed(t); !slices.Equal(got, []string{opened.SessionID}) {
		t.Fatalf("first replica pushed %v", got)
	}
	second.cursor = first.cursor
	if !second.quiet(t) {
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
	settle(t, first, second)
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
	if batch := waitOnce(t, rep.events, rep.cursor, pollPatience); !batch.Resync {
		t.Fatalf("after the listener reconnected: %+v", batch)
	}
}

// A revoke that began first and commits last: the later revoke's closure is held back while the
// earlier transaction is open, so the poll's cursor never passes it, and both arrive once it commits.
func TestLivePush_TwoRevokesCommittedInReverseOrderBothReachThePoll(t *testing.T) {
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
	if !rep.quiet(t) {
		t.Fatal("a closure passed a transaction still open")
	}
	p.sessionClosed(t, memberSession)
	must(t, first.Commit())
	want := []string{memberSession, opened.SessionID}
	if got := rep.collect(t, nil, want...); !containsAll(got, want) {
		t.Fatalf("after the earlier revoke committed the poll got %v, want %v", got, want)
	}
}

// A resync recorded through one replica reaches a poll that is on another.
func TestLivePush_AResyncRecordedOnOneReplicaReachesAPollOnAnother(t *testing.T) {
	p := newPushLive(t)
	p.startReplica(t)
	other := p.startReplica(t)
	must(t, NewPostgresStore(p.platform.DB()).RecordResync(context.Background(), "test"))
	if batch := waitOnce(t, other.events, other.cursor, pollPatience); !batch.Resync {
		t.Fatalf("the other replica's poll: %+v", batch)
	}
}

// Round 3: a change that began first and commits last (L, keyX), a replica slower than another to
// handle it, a change committed meanwhile (W), and a poll that moves from the slow replica to the fast
// one with the cursor the slow one handed out. The poll must get every closure.
func TestLivePush_APollMovingFromASlowReplicaToAFastOneGetsEveryClosure(t *testing.T) {
	p := newPushLive(t)
	sessionZ := p.addMember(t, userZ, keyZ)
	sessionW := p.addMember(t, userW, keyW)
	gate := &gatedPush{key: keyX}
	slow := p.startReplicaWith(t, func(svc pushService) pushService { gate.pushService = svc; return gate })
	fast := p.startReplica(t)
	t.Cleanup(gate.releaseIfHeld)
	settle(t, slow, fast)
	opened := p.open()
	if !opened.Allow {
		t.Fatal("open")
	}
	gate.hold()
	ctx := context.Background()
	late, err := p.platform.DB().BeginTx(ctx, nil)
	must(t, err)
	defer func() { _ = late.Rollback() }()
	_, err = late.ExecContext(ctx, `UPDATE ssh_keys SET revoked_at = now() WHERE id = $1`, keyX)
	must(t, err)
	p.exec(t, `UPDATE ssh_keys SET revoked_at = now() WHERE id = $1`, keyZ)
	must(t, late.Commit())
	served := slow.collect(t, nil, sessionZ)
	watch := *fast
	if got := watch.collect(t, nil, opened.SessionID, sessionZ); !containsAll(got, []string{opened.SessionID, sessionZ}) {
		t.Fatalf("the fast replica served %v", got)
	}
	p.exec(t, `UPDATE ssh_keys SET revoked_at = now() WHERE id = $1`, keyW)
	if got := watch.collect(t, nil, sessionW); !slices.Contains(got, sessionW) {
		t.Fatalf("the fast replica served %v, want %s", got, sessionW)
	}
	answer := make(chan Batch, 1)
	failed := make(chan error, 1)
	go func() {
		batch, err := slow.events.Wait(ctx, slow.cursor, pollPatience)
		failed <- err
		answer <- batch
	}()
	time.Sleep(100 * time.Millisecond)
	gate.release()
	must(t, <-failed)
	first := <-answer
	if first.Resync {
		t.Fatalf("the slow replica asked for a resync: %+v", first)
	}
	moved := &replica{events: fast.events, cursor: first.Cursor}
	want := []string{sessionZ, opened.SessionID, sessionW}
	if served = moved.collect(t, append(served, first.Close...), want...); !containsAll(served, want) {
		t.Fatalf("the poll that moved got %v in all, want %v", served, want)
	}
}
