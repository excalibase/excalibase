package sshbastion

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"slices"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

// fakeRechecker answers every recheck with closeIDs, or fails the first
// failFirst calls (all of them with failAlways), and records what it was asked.
type fakeRechecker struct {
	mu         sync.Mutex
	closeIDs   []string
	failFirst  int
	failAlways bool
	calls      [][]string
}

func (r *fakeRechecker) Recheck(_ context.Context, ids []string) ([]string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, append([]string(nil), ids...))
	if r.failAlways || len(r.calls) <= r.failFirst {
		return nil, errors.New("control plane away")
	}
	return append([]string(nil), r.closeIDs...), nil
}

func (r *fakeRechecker) closeNext(ids ...string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.closeIDs = ids
}

func (r *fakeRechecker) callCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.calls)
}

func (r *fakeRechecker) asked(id string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, call := range r.calls {
		if slices.Contains(call, id) {
			return true
		}
	}
	return false
}

const testRecheckInterval = 20 * time.Millisecond

func startRecheckedBastion(t *testing.T, rechecker *fakeRechecker, maxMissed int) (*harness, ssh.Channel) {
	t.Helper()
	h := startBastionWith(t, allowAll(), bastionSetup{configure: func(c *Config) {
		c.Rechecker = rechecker
		c.RecheckInterval = testRecheckInterval
		c.RecheckMaxMissed = maxMissed
	}})
	client := h.login(t, newEd25519Signer(t), keyIDA)
	ch, reqs, err := client.OpenChannel(channelDirectTCPIP, directTCPIPPayload(testProjectHost, testProjectPort))
	if err != nil {
		t.Fatalf("open forward: %v", err)
	}
	t.Cleanup(func() { _ = ch.Close() })
	go ssh.DiscardRequests(reqs)
	echoRoundTrip(t, ch, "ping")
	return h, ch
}

// assertChannelEnds waits for the forward to be closed by the bastion.
func assertChannelEnds(t *testing.T, ch ssh.Channel) {
	t.Helper()
	ended := make(chan struct{})
	go func() {
		_, _ = io.Copy(io.Discard, ch)
		close(ended)
	}()
	select {
	case <-ended:
	case <-time.After(3 * time.Second):
		t.Fatal("the forward stayed open")
	}
}

func TestRecheckSendsEveryLiveSession(t *testing.T) {
	rechecker := &fakeRechecker{}
	startRecheckedBastion(t, rechecker, 3)
	if !eventually(func() bool { return rechecker.asked(testSessionID) }) {
		t.Fatal("the live session was never rechecked")
	}
}

func TestRecheckClosesTheForwardItNamesAndReportsWhy(t *testing.T) {
	rechecker := &fakeRechecker{}
	h, ch := startRecheckedBastion(t, rechecker, 3)
	rechecker.closeNext(testSessionID)
	assertChannelEnds(t, ch)
	if got := waitForReport(t, h, testSessionID); got.Reason != reasonRecheck {
		t.Fatalf("closed with reason %q, want %q", got.Reason, reasonRecheck)
	}
}

func TestRecheckLeavesForwardsItDoesNotName(t *testing.T) {
	rechecker := &fakeRechecker{closeIDs: []string{sessionID(9)}}
	_, ch := startRecheckedBastion(t, rechecker, 3)
	start := rechecker.callCount()
	if !eventually(func() bool { return rechecker.callCount() >= start+5 }) {
		t.Fatal("rechecks stopped")
	}
	echoRoundTrip(t, ch, "still here")
}

// The control plane away for maxMissed rechecks in a row closes every
// forward: a revoke it could not tell us about must not live on.
func TestMissedRechecksCloseEveryForward(t *testing.T) {
	rechecker := &fakeRechecker{failAlways: true}
	h, ch := startRecheckedBastion(t, rechecker, 3)
	assertChannelEnds(t, ch)
	if calls := rechecker.callCount(); calls < 3 {
		t.Fatalf("closed after %d missed rechecks, want at least 3", calls)
	}
	if got := waitForReport(t, h, testSessionID); got.Reason != reasonRecheckMissed {
		t.Fatalf("closed with reason %q, want %q", got.Reason, reasonRecheckMissed)
	}
}

func TestFewerMissesThanTheLimitKeepForwards(t *testing.T) {
	rechecker := &fakeRechecker{failFirst: 2}
	_, ch := startRecheckedBastion(t, rechecker, 3)
	if !eventually(func() bool { return rechecker.callCount() >= 8 }) {
		t.Fatal("rechecks stopped")
	}
	echoRoundTrip(t, ch, "still here")
}

// A success between misses starts the count again.
func TestASuccessfulRecheckResetsTheMissCount(t *testing.T) {
	s := &Server{live: newLiveForwards(), recheckMaxMissed: 2, recheckBatch: maxRecheckBatch, logger: discardLogger()}
	closed := 0
	s.live.add(testSessionID, func() { closed++ })
	failing := &fakeRechecker{failAlways: true}
	ok := &fakeRechecker{}
	for _, r := range []Rechecker{failing, ok, failing, ok, failing} {
		s.rechecker = r
		s.recheckOnce(context.Background())
	}
	if closed != 0 {
		t.Fatal("misses separated by successes closed the forward")
	}
}

func TestRechecksAreSentInBatchesTheControlPlaneTakes(t *testing.T) {
	rechecker := &fakeRechecker{}
	s := &Server{live: newLiveForwards(), recheckMaxMissed: 3, recheckBatch: 2, rechecker: rechecker, logger: discardLogger()}
	for i := range 5 {
		s.live.add(sessionID(i), func() {})
	}
	s.recheckOnce(context.Background())
	if rechecker.callCount() != 3 {
		t.Fatalf("%d calls for 5 sessions in batches of 2, want 3", rechecker.callCount())
	}
	seen := map[string]bool{}
	for _, call := range rechecker.calls {
		if len(call) > 2 {
			t.Fatalf("a batch of %d", len(call))
		}
		for _, id := range call {
			seen[id] = true
		}
	}
	if len(seen) != 5 {
		t.Fatalf("asked about %d of 5 sessions", len(seen))
	}
}

// One failed batch is a missed recheck for the round, even if others answered.
func TestOneFailedBatchCountsAsAMiss(t *testing.T) {
	rechecker := &fakeRechecker{failFirst: 1}
	s := &Server{live: newLiveForwards(), recheckMaxMissed: 1, recheckBatch: 1, rechecker: rechecker, logger: discardLogger()}
	closed := 0
	s.live.add(sessionID(1), func() { closed++ })
	s.live.add(sessionID(2), func() { closed++ })
	s.recheckOnce(context.Background())
	if closed != 2 {
		t.Fatalf("closed %d of 2 forwards after the allowed miss, want 2", closed)
	}
}

func discardLogger() *slog.Logger { return slog.New(slog.DiscardHandler) }
