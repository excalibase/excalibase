package sshbastion

import (
	"context"
	"io"
	"slices"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

// recheckRig is a served bastion whose opens each get their own session id.
type recheckRig struct {
	h     *harness
	clock *lockedClock
	auth  *seqAuthorizer
}

func newRecheckRig(t *testing.T, configure func(*Config)) *recheckRig {
	t.Helper()
	clock, auth := newLockedClock(), &seqAuthorizer{}
	h := startBastionWith(t, allowAll(), bastionSetup{authorizer: auth, configure: func(c *Config) {
		c.now = clock.now
		if configure != nil {
			configure(c)
		}
	}})
	return &recheckRig{h: h, clock: clock, auth: auth}
}

// openLive opens a forward and waits until the bastion holds it as live.
func (r *recheckRig) openLive(t *testing.T, client *ssh.Client, want int) ssh.Channel {
	t.Helper()
	ch := mustForward(t, client)
	if !eventually(func() bool { return len(r.h.server.liveSessionIDs()) == want }) {
		t.Fatalf("live sessions = %v, want %d", r.h.server.liveSessionIDs(), want)
	}
	return ch
}

// channelClosed reports whether the bastion closed ch.
func channelClosed(ch ssh.Channel) bool {
	done := make(chan struct{})
	go func() {
		_, _ = io.Copy(io.Discard, ch)
		close(done)
	}()
	select {
	case <-done:
		return true
	case <-time.After(waitLimit):
		return false
	}
}

func (r *recheckRig) closeReason(sessionID string) string {
	var reason string
	eventually(func() bool {
		for _, report := range r.h.reports.sent() {
			if report.SessionID == sessionID {
				reason = report.Reason
				return true
			}
		}
		return false
	})
	return reason
}

func TestARecheckClosesTheTunnelsTheControlPlaneNames(t *testing.T) {
	r := newRecheckRig(t, nil)
	client := r.h.login(t, newEd25519Signer(t), "sshk_recheck")
	first := r.openLive(t, client, 1)
	second := r.openLive(t, client, 2)
	r.h.recheck.answer([]string{sessionID(1)}, nil)
	r.h.server.recheckOnce(context.Background())
	if !channelClosed(first) {
		t.Fatal("the named tunnel is still open")
	}
	echoRoundTrip(t, second, "still here")
	asked := r.h.recheck.calls()
	if len(asked) != 1 || !slices.Equal(sortedCopy(asked[0]), []string{sessionID(1), sessionID(2)}) {
		t.Fatalf("recheck asked about %v, want both live sessions", asked)
	}
	if got := r.closeReason(sessionID(1)); got != reasonRecheck {
		t.Fatalf("close reason = %q, want %q", got, reasonRecheck)
	}
}

func sortedCopy(ids []string) []string {
	out := slices.Clone(ids)
	slices.Sort(out)
	return out
}

func TestThreeMissedRechecksInARowCloseEveryTunnel(t *testing.T) {
	r := newRecheckRig(t, nil)
	client := r.h.login(t, newEd25519Signer(t), "sshk_missed")
	first := r.openLive(t, client, 1)
	second := r.openLive(t, client, 2)
	r.h.recheck.answer(nil, errTestDown)
	ctx := context.Background()
	r.h.server.recheckOnce(ctx)
	r.h.server.recheckOnce(ctx)
	echoRoundTrip(t, first, "two misses")
	r.h.server.recheckOnce(ctx)
	if !channelClosed(first) || !channelClosed(second) {
		t.Fatal("three missed rechecks left a tunnel open")
	}
	if got := r.closeReason(sessionID(2)); got != reasonRecheckMissed {
		t.Fatalf("close reason = %q, want %q", got, reasonRecheckMissed)
	}
}

func TestAnAnsweredRecheckResetsTheMissCount(t *testing.T) {
	r := newRecheckRig(t, nil)
	client := r.h.login(t, newEd25519Signer(t), "sshk_reset")
	ch := r.openLive(t, client, 1)
	ctx := context.Background()
	for _, fail := range []bool{true, true, false, true, true} {
		if fail {
			r.h.recheck.answer(nil, errTestDown)
		} else {
			r.h.recheck.answer(nil, nil)
		}
		r.h.server.recheckOnce(ctx)
	}
	echoRoundTrip(t, ch, "misses were not in a row")
}

// The hard lifetime is enforced by the bastion alone, so it holds while the
// control plane is down.
func TestATunnelIsClosedAtItsHardLifetime(t *testing.T) {
	r := newRecheckRig(t, func(c *Config) { c.MaxTunnelLifetime = 12 * time.Hour })
	r.h.recheck.answer(nil, errTestDown)
	client := r.h.login(t, newEd25519Signer(t), "sshk_lifetime")
	ch := r.openLive(t, client, 1)
	r.clock.advance(12*time.Hour - time.Second)
	r.h.server.recheckOnce(context.Background())
	echoRoundTrip(t, ch, "a second short")
	r.clock.advance(time.Second)
	r.h.server.recheckOnce(context.Background())
	if !channelClosed(ch) {
		t.Fatal("a tunnel outlived its hard lifetime")
	}
	if got := r.closeReason(sessionID(1)); got != reasonLifetime {
		t.Fatalf("close reason = %q, want %q", got, reasonLifetime)
	}
}

func TestNoLiveTunnelMeansNoRecheckCall(t *testing.T) {
	r := newRecheckRig(t, nil)
	r.h.server.recheckOnce(context.Background())
	if calls := r.h.recheck.calls(); len(calls) != 0 {
		t.Fatalf("recheck called with nothing live: %v", calls)
	}
}

func TestAClosedTunnelLeavesTheLiveSet(t *testing.T) {
	r := newRecheckRig(t, nil)
	client := r.h.login(t, newEd25519Signer(t), "sshk_leaves")
	ch := r.openLive(t, client, 1)
	_ = ch.Close()
	if !eventually(func() bool { return len(r.h.server.liveSessionIDs()) == 0 }) {
		t.Fatalf("a closed tunnel stayed live: %v", r.h.server.liveSessionIDs())
	}
}

// Misses count only while tunnels are live: a round with none resets the
// count, so a later tunnel is not closed by one miss (review of PR 1003, item 4).
func TestARoundWithNoTunnelsResetsTheMissCount(t *testing.T) {
	r := newRecheckRig(t, nil)
	client := r.h.login(t, newEd25519Signer(t), "sshk_quiet")
	first := r.openLive(t, client, 1)
	r.h.recheck.answer(nil, errTestDown)
	ctx := context.Background()
	r.h.server.recheckOnce(ctx)
	r.h.server.recheckOnce(ctx)
	_ = first.Close()
	if !eventually(func() bool { return len(r.h.server.liveSessionIDs()) == 0 }) {
		t.Fatal("the closed tunnel stayed live")
	}
	r.h.server.recheckOnce(ctx)
	second := r.openLive(t, client, 1)
	r.h.server.recheckOnce(ctx)
	echoRoundTrip(t, second, "one miss after a quiet round")
}

// The control plane takes at most maxRecheckBatch ids a call, so more live
// tunnels are rechecked in batches; a batch that fails is a miss, and the
// others' answers still close their tunnels.
func TestARecheckSendsBatchesTheControlPlaneTakes(t *testing.T) {
	r := newRecheckRig(t, nil)
	r.h.server.recheckBatch = 2
	client := r.h.login(t, newEd25519Signer(t), "sshk_batches")
	var chans []ssh.Channel
	for n := 1; n <= 3; n++ {
		chans = append(chans, r.openLive(t, client, n))
	}
	r.h.recheck.answer([]string{sessionID(3)}, nil)
	r.h.server.recheckOnce(context.Background())
	calls := r.h.recheck.calls()
	if len(calls) != 2 || len(calls[0])+len(calls[1]) != 3 || len(calls[0]) > 2 || len(calls[1]) > 2 {
		t.Fatalf("recheck calls %v, want 3 ids in batches of at most 2", calls)
	}
	if !channelClosed(chans[2]) {
		t.Fatal("the named tunnel is still open")
	}
	echoRoundTrip(t, chans[0], "not named")
}
