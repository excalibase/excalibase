package auth

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/ratelimit"
)

func newKeyAuditor(sink AuditSink, counter ratelimit.Counter, perKey, perNetwork, overall int) *FailedKeyAuditor {
	return NewFailedKeyAuditor(sink, counter, features.NewStatic(features.AccessKeys), perKey, perNetwork, overall, testFailureWindow)
}

func burnOverallBudget(t *testing.T, lookup TokenLookup, auditor *FailedKeyAuditor, networks int) {
	t.Helper()
	stranger, _ := GenerateAccessKey()
	for i := 0; i < networks; i++ {
		serveAudited(lookup, auditor, stranger.Raw, fmt.Sprintf("198.51.100.%d", i+1))
	}
}

func TestStrangersCannotUseUpTheBudgetForAnExistingKey(t *testing.T) {
	lookup, key := newKeyFixture(t)
	wrong, _ := GenerateAccessKey()
	sink := &recordingSink{}
	auditor := newKeyAuditor(sink, ratelimit.NewMemory(), 3, 5, 10)
	burnOverallBudget(t, lookup, auditor, 40)
	if sink.count() != 10 {
		t.Fatalf("strangers wrote %d entries, want the overall budget of 10", sink.count())
	}
	for i := 0; i < 8; i++ {
		serveAudited(lookup, auditor, key.KeyID+"."+wrong.Secret, fmt.Sprintf("192.0.2.%d", i+1))
	}
	if got := sink.count() - 10; got != 3 {
		t.Fatalf("attempts on the existing key wrote %d entries after the flood, want its own budget of 3", got)
	}
	for _, e := range sink.entries[10:] {
		if e.ResourceID != key.KeyID {
			t.Fatalf("entry %+v is not about the existing key", e)
		}
	}
}

func TestAttemptsOnAnExistingKeyDoNotSpendTheOverallBudget(t *testing.T) {
	lookup, key := newKeyFixture(t)
	wrong, _ := GenerateAccessKey()
	sink := &recordingSink{}
	auditor := newKeyAuditor(sink, ratelimit.NewMemory(), 5, 5, 4)
	for i := 0; i < 30; i++ {
		serveAudited(lookup, auditor, key.KeyID+"."+wrong.Secret, fmt.Sprintf("192.0.2.%d", i+1))
	}
	if sink.count() != 5 {
		t.Fatalf("one key wrote %d entries, want its budget of 5", sink.count())
	}
	burnOverallBudget(t, lookup, auditor, 20)
	if got := sink.count() - 5; got != 4 {
		t.Fatalf("strangers wrote %d entries, want the whole overall budget of 4", got)
	}
}

// refundCounter counts the refunds of each key.
type refundCounter struct {
	ratelimit.Counter
	mu      sync.Mutex
	refunds map[string]int
}

func (c *refundCounter) Refund(ctx context.Context, key string, windowStart time.Time) error {
	c.mu.Lock()
	c.refunds[key]++
	c.mu.Unlock()
	return c.Counter.Refund(ctx, key, windowStart)
}

func TestRowsTheOverallBudgetRefusesDoNotSpendTheNetworkBudget(t *testing.T) {
	lookup, _ := newKeyFixture(t)
	counter := &refundCounter{Counter: ratelimit.NewMemory(), refunds: map[string]int{}}
	auditor := newKeyAuditor(&recordingSink{}, counter, 5, 5, 1)
	stranger, _ := GenerateAccessKey()
	serveAudited(lookup, auditor, stranger.Raw, "198.51.100.1")
	for i := 0; i < 3; i++ {
		serveAudited(lookup, auditor, stranger.Raw, "198.51.100.2")
	}
	if got := counter.refunds["access-key-failure-audit|198.51.100.2"]; got != 3 {
		t.Fatalf("%d network hits given back, want 3", got)
	}
}

// gateCounter blocks every Take until released and counts how many wait at once.
type gateCounter struct {
	ratelimit.Counter
	release  chan struct{}
	inFlight atomic.Int64
	peak     atomic.Int64
}

func (c *gateCounter) Take(ctx context.Context, key string, limit int, window time.Duration) (ratelimit.Result, error) {
	now := c.inFlight.Add(1)
	defer c.inFlight.Add(-1)
	for {
		peak := c.peak.Load()
		if now <= peak || c.peak.CompareAndSwap(peak, now) {
			break
		}
	}
	<-c.release
	return c.Counter.Take(ctx, key, limit, window)
}

func answerWithoutWaiting(t *testing.T, h http.Handler, raw string) {
	t.Helper()
	done := make(chan int, 1)
	go func() {
		req := httptest.NewRequest("GET", "/", nil)
		req.RemoteAddr = "203.0.113.9:4000"
		req.Header.Set("Authorization", testTokenBearer+raw)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		done <- rec.Code
	}()
	select {
	case code := <-done:
		if code != http.StatusUnauthorized {
			t.Errorf("answered %d", code)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the answer waited on the audit budget")
	}
}

func TestAnswersNeverWaitOnTheBudgetAndWorkStaysBounded(t *testing.T) {
	lookup, key := newKeyFixture(t)
	wrong, _ := GenerateAccessKey()
	counter := &gateCounter{Counter: ratelimit.NewMemory(), release: make(chan struct{})}
	auditor := newKeyAuditor(&recordingSink{}, counter, 5, 5, 10)
	h := ExtractAuthRecorded(lookup, nil, auditor)(RequireAuth(okHandler()))
	for i := 0; i < 300; i++ {
		answerWithoutWaiting(t, h, key.KeyID+"."+wrong.Secret)
		answerWithoutWaiting(t, h, wrong.Raw)
	}
	close(counter.release)
	auditor.Wait()
	if peak := counter.peak.Load(); peak > 2*maxPendingAudits {
		t.Fatalf("%d budget checks ran at once, want at most %d", peak, 2*maxPendingAudits)
	}
}

func TestExistingAndUnknownKeysAreAnsweredAlike(t *testing.T) {
	lookup, key := newKeyFixture(t)
	wrong, _ := GenerateAccessKey()
	auditor := newKeyAuditor(&recordingSink{}, ratelimit.NewMemory(), 5, 5, 10)
	known := serveAudited(lookup, auditor, key.KeyID+"."+wrong.Secret, "203.0.113.7")
	unknown := serveAudited(lookup, auditor, wrong.Raw, "203.0.113.7")
	if known.Code != unknown.Code || strings.TrimSpace(known.Body.String()) != strings.TrimSpace(unknown.Body.String()) {
		t.Fatalf("existing and unknown keys are answered differently: %d %q vs %d %q", known.Code, known.Body, unknown.Code, unknown.Body)
	}
}

func TestOneNetworkCannotFillThePoolForStoredKeys(t *testing.T) {
	counter := &gateCounter{Counter: ratelimit.NewMemory(), release: make(chan struct{})}
	sink := &recordingSink{}
	auditor := newKeyAuditor(sink, counter, 1000, 5, 10)
	attacker, victim := "203.0.113.9", "198.51.100.7"
	for i := 0; i < 10*maxPendingAudits; i++ {
		auditor.Record(context.Background(), "EXCKATTACKER", attacker, true)
	}
	auditor.Record(context.Background(), "EXCKVICTIM", victim, true)
	deadline := time.Now().Add(2 * time.Second)
	for counter.inFlight.Load() < knownAuditsPerNetwork+1 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if held := counter.inFlight.Load(); held != knownAuditsPerNetwork+1 {
		t.Fatalf("%d budget checks in flight, want %d from the attacker and the victim's", held, knownAuditsPerNetwork+1)
	}
	close(counter.release)
	auditor.Wait()
	victimRows := 0
	for _, entry := range sink.entries {
		if entry.ResourceID == "EXCKVICTIM" {
			victimRows++
		}
	}
	if victimRows != 1 {
		t.Fatalf("the victim's failure left %d rows, want 1", victimRows)
	}
	if len(auditor.perNetworkPending) != 0 {
		t.Fatalf("%d networks still tracked after every check ended", len(auditor.perNetworkPending))
	}
}
